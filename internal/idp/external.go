package idp

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// External mode (#0194): ShortLinks signs in through a standalone Portiko
// provider on another host (PORTIKO_ISSUER). Nothing of the provider runs in
// this process: no schema, no migration, no client registration, no mail. The
// operator of that provider registers ShortLinks as a client (docs/configuration.md).

const (
	// externalHTTPTimeout bounds each call the rp makes to the issuer
	// (discovery, keys, token exchange, end-session).
	externalHTTPTimeout = 15 * time.Second
	// bindBackoffStart and bindBackoffMax bound the wait between attempts to
	// reach the issuer at startup.
	bindBackoffStart = time.Second
	bindBackoffMax   = time.Minute
)

// mountExternal serves the Portiko sign-in routes in front of next, with /id
// and /id/... answering 404 (there is no embedded provider), and starts binding
// the relying party to the issuer in the background.
//
// The issuer may be down when ShortLinks starts. Binding runs in a goroutine
// that retries with exponential backoff until it succeeds or ctx ends; until
// then the Portiko routes answer 503 with Retry-After and the guards answer 503
// (never 200: an unbound Portal lets nothing through), and every other route is
// served as usual.
func mountExternal(ctx context.Context, next http.Handler, portal *Portal) http.Handler {
	go portal.bindExternal(ctx)
	return mountAt(http.NotFoundHandler(), portal.Wrap(next))
}

// bindExternal binds to the configured issuer, retrying until it works.
func (p *Portal) bindExternal(ctx context.Context) {
	issuer := p.cfg.PortikoIssuer
	delay := p.backoffStart
	if delay <= 0 {
		delay = bindBackoffStart
	}
	for attempt := 1; ; attempt++ {
		hc := &http.Client{Timeout: externalHTTPTimeout}
		attemptCtx, cancel := context.WithTimeout(ctx, StartupTimeout)
		err := p.bindTo(attemptCtx, issuer, hc)
		cancel()
		if err == nil {
			slog.Info("portiko: signing in through the external provider", "issuer", issuer, "client_id", clientID(p.cfg), "attempts", attempt)
			if st := p.state.Load(); st != nil {
				go st.sessions.RunPruner(ctx, time.Hour)
			}
			return
		}
		logBindFailure(issuer, attempt, delay, err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if delay *= 2; delay > bindBackoffMax {
			delay = bindBackoffMax
		}
	}
}

// logBindFailure logs one failed attempt to bind to the issuer. The first
// failure and every tenth after it log at Error, the rest at Warn, so a long
// outage is visible without filling the log. A failure that retrying cannot fix
// (the issuer names itself differently, or speaks no protocol version we do)
// says so, though binding keeps retrying in case the provider is corrected.
func logBindFailure(issuer string, attempt int, delay time.Duration, err error) {
	level := slog.LevelWarn
	if attempt == 1 || attempt%10 == 0 {
		level = slog.LevelError
	}
	msg := "portiko: cannot bind to the external Portiko provider; sign-in answers 503 until it can"
	if m := err.Error(); strings.Contains(m, "does not match") || strings.Contains(m, "no common protocol version") {
		msg = "portiko: cannot bind to the external Portiko provider, and retrying will not fix this: check PORTIKO_ISSUER and the provider's version; sign-in answers 503"
	}
	slog.Log(context.Background(), level, msg, "issuer", issuer, "attempt", attempt, "retry_in", delay.String(), "err", err)
}

// Bound reports whether the relying party is bound to its provider, so sign-in
// works.
func (p *Portal) Bound() bool { return p.state.Load() != nil }
