// Package audit provides the append-only audit log write path.
//
// Every significant action in the system — authentication events, link
// lifecycle, admin actions — writes a row to the audit_log table through this
// package. Rows are only ever inserted; they are never updated or deleted.
//
// # Write semantics and the audit-failure policy
//
// An audit write must NEVER break the user's request: the action it records has
// already succeeded by the time we try to log it, so a failed insert is logged
// and swallowed rather than propagated. Two helpers encode this:
//
//   - Write writes through the shared pool. It returns the insert error so a
//     caller may inspect it (the audit integration test does), but callers in the
//     request path use Record instead, which logs-and-continues. This is the
//     fire-and-forget path used by the API/admin handlers, whose store call has
//     already committed by the time the audit entry is written.
//
//   - WriteTx writes through an already-open pgx.Tx, for any caller that owns
//     the transaction for the mutation it's recording. The auth ceremonies
//     (registration finish, login finish, recovery finish) open a transaction to
//     make account/credential/session creation atomic; their audit entries are
//     written inside that same transaction so a committed action can never lose
//     its audit row, and a rolled-back action never leaves a stray one. Because
//     the failure of an in-transaction audit insert would abort the surrounding
//     transaction (poisoning the pgx connection state), WriteTx returns its error
//     and the caller treats it like any other step of the ceremony.
//
//     internal/campaigns.Store (#0098-#0099) follows the same rule for a
//     different reason: every mutation it performs (CreateCampaign,
//     UpdateCampaign, ArchiveCampaign, DeleteCampaign, AssignLinkToCampaign,
//     UnassignLinkFromCampaign) writes its audit row via WriteTx inside the
//     same transaction as the mutation — not because campaign management is a
//     "ceremony", but because the same atomicity argument applies uniformly to
//     every write that store performs. That is a cleaner line to draw than
//     splitting by whether a given caller happens to look like an auth
//     ceremony.
//
// In short: request-path code whose action has already committed by the time
// it logs uses Record (log-and-continue) — this covers most API/admin
// handlers, including link creation and campaign batch-create. Code that owns
// the transaction for the mutation it's recording uses WriteTx so the audit
// row commits or rolls back atomically with the action — this covers the auth
// ceremonies and every campaigns.Store mutation.
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// querier is the subset of pgx the writer uses. *pgxpool.Pool and pgx.Tx both
// satisfy it, so the same INSERT runs against the pool directly or inside a
// transaction.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Entry is one audit_log row to be written. Pointer fields are nullable: a nil
// ActorID/UserID/TargetID inserts SQL NULL (e.g. pre-auth events carry a nil
// ActorID). Metadata is marshalled to JSONB; a nil Metadata stores SQL NULL.
// IP is the actor's client IP as a string (e.g. from the X-Forwarded-For →
// RemoteAddr boundary helper); an empty IP stores NULL.
type Entry struct {
	ActorID    *int64
	UserID     *int64
	Action     string
	TargetType string
	TargetID   *int64
	Metadata   any
	IP         string
}

// Logger is the append-only audit writer over the shared pgx pool. It is safe
// for concurrent use (the pool is). Construct it once in main and inject it into
// every service/handler that records actions.
type Logger struct {
	pool *pgxpool.Pool
	log  *slog.Logger
}

// New constructs a Logger over the shared connection pool. A nil slog logger
// falls back to the default logger so Record always has somewhere to report a
// swallowed write failure.
func New(pool *pgxpool.Pool) *Logger {
	return &Logger{pool: pool, log: slog.Default()}
}

// Write inserts the entry through the shared pool and returns any insert error.
// The action being recorded has already succeeded, so request-path callers
// should prefer Record (which logs-and-continues); Write exists for callers —
// including tests — that want to observe the result.
func (l *Logger) Write(ctx context.Context, e Entry) error {
	return insert(ctx, l.pool, e)
}

// WriteTx inserts the entry through an already-open transaction so the audit row
// commits or rolls back atomically with the action that opened the tx. It
// returns the insert error; the caller (an auth ceremony) treats a failure like
// any other step and rolls the whole transaction back. Use this only from code
// that owns the transaction.
func (l *Logger) WriteTx(ctx context.Context, tx pgx.Tx, e Entry) error {
	return insert(ctx, tx, e)
}

// Record writes the entry through the pool and swallows any error, logging it at
// WARN. This is the fire-and-forget path for request handlers: the action has
// already committed, so a failed audit insert must not surface to the user. The
// returned value is intentionally none — callers cannot (and should not) act on
// the outcome.
func (l *Logger) Record(ctx context.Context, e Entry) {
	if err := insert(ctx, l.pool, e); err != nil {
		l.log.Warn("audit: write failed (action recorded, audit row lost)",
			"action", e.Action, "target_type", e.TargetType, "err", err)
	}
}

// insert runs the single parameterized INSERT against any querier. Metadata is
// JSON-marshalled into the JSONB column; nullable pointer columns and an empty
// IP map to SQL NULL. created_at defaults to now() at the database.
func insert(ctx context.Context, q querier, e Entry) error {
	var metaJSON []byte
	if e.Metadata != nil {
		b, err := json.Marshal(e.Metadata)
		if err != nil {
			return fmt.Errorf("audit: marshalling metadata for %q: %w", e.Action, err)
		}
		metaJSON = b
	}
	if tok, ok := apiTokenFrom(ctx); ok {
		b, err := withAPITokenMetadata(metaJSON, tok, viaFrom(ctx))
		if err != nil {
			return fmt.Errorf("audit: annotating metadata for %q: %w", e.Action, err)
		}
		metaJSON = b
	}

	// An empty IP string would be rejected by the INET column, so map it to NULL.
	var ip any
	if e.IP != "" {
		ip = e.IP
	}

	// metaJSON is nil when Metadata was nil, which pgx encodes as SQL NULL for the
	// JSONB column.
	var meta any
	if metaJSON != nil {
		meta = metaJSON
	}

	_, err := q.Exec(ctx,
		`INSERT INTO audit_log
		     (actor_id, user_id, action, target_type, target_id, metadata, ip_address)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		e.ActorID, e.UserID, e.Action, nullIfEmpty(e.TargetType), e.TargetID, meta, ip,
	)
	if err != nil {
		return fmt.Errorf("audit: inserting %q: %w", e.Action, err)
	}
	return nil
}

// nullIfEmpty maps an empty string to nil so an unset target_type stores SQL
// NULL rather than an empty string.
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

type actorKey struct{}

// WithActor records who is acting, for stores that are given only the owner.
// They differ inside a workspace (#0201): the workspace owns the link, a person
// changes it.
func WithActor(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, actorKey{}, id)
}

// ActorFrom returns the acting user set by WithActor, or fallback.
func ActorFrom(ctx context.Context, fallback int64) int64 {
	if id, ok := ctx.Value(actorKey{}).(int64); ok {
		return id
	}
	return fallback
}

// apiTokenKey is the context key under which WithAPIToken stores the token a
// request authenticated with.
type apiTokenKey struct{}

// APITokenRef identifies the API token behind a request, for attribution.
type APITokenRef struct {
	ID   int64
	Name string
}

// WithAPIToken marks ctx as belonging to a request authenticated by an API
// token. Every audit row written under that context — by any handler or store,
// through Write, WriteTx, or Record — gets {"via":"api_token",
// "api_token_id":…, "api_token_name":…} merged into its metadata, so the log
// answers "what did the agent do?" without every call site having to know.
// The auth middleware sets this; nothing else should.
func WithAPIToken(ctx context.Context, ref APITokenRef) context.Context {
	return context.WithValue(ctx, apiTokenKey{}, ref)
}

func apiTokenFrom(ctx context.Context) (APITokenRef, bool) {
	ref, ok := ctx.Value(apiTokenKey{}).(APITokenRef)
	return ref, ok
}

// withAPITokenMetadata merges the token attribution into a marshalled metadata
// object (nil means no metadata yet). Metadata that is not a JSON object — no
// call site writes one today — is nested under "metadata" rather than dropped.
func withAPITokenMetadata(metaJSON []byte, ref APITokenRef, via string) ([]byte, error) {
	m := map[string]any{}
	if metaJSON != nil {
		if err := json.Unmarshal(metaJSON, &m); err != nil {
			var v any
			if err := json.Unmarshal(metaJSON, &v); err != nil {
				return nil, err
			}
			m = map[string]any{"metadata": v}
		}
	}
	if via == "" {
		via = "api_token"
	}
	m["via"] = via
	m["api_token_id"] = ref.ID
	m["api_token_name"] = ref.Name
	return json.Marshal(m)
}

// viaKey is the context key under which WithVia stores the call's source.
type viaKey struct{}

// WithVia overrides the "via" value written into token-attributed audit
// metadata, which is "api_token" by default. The MCP server sets "mcp" on the
// context of its in-process REST dispatch so the log shows an agent's tool
// call as such, still with the token's id and name. It has no effect on a
// context that carries no API token.
func WithVia(ctx context.Context, via string) context.Context {
	return context.WithValue(ctx, viaKey{}, via)
}

func viaFrom(ctx context.Context) string {
	v, _ := ctx.Value(viaKey{}).(string)
	return v
}
