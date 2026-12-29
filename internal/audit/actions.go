package audit

// Action constants are the canonical event-type strings written to
// audit_log.action. They reproduce the PRD's Action catalogue verbatim; every
// call site references one of these rather than a string literal so a typo
// cannot silently fragment the log.
const (
	// Account lifecycle.
	ActionAccountRegistrationStarted = "account.registration_started" // actor NULL (pre-auth)
	ActionAccountRegistered          = "account.registered"
	ActionAccountLogin               = "account.login"
	ActionAccountLogout              = "account.logout"
	ActionAccountRecoveryStarted     = "account.recovery_started" // actor NULL (pre-auth)
	ActionAccountRecovered           = "account.recovered"
	// account.deactivated / account.reactivated are admin-on-other-user actions
	// that belong to admin user management (#0028). They have no call site yet;
	// the constants are defined here so #0028 can use the same API trivially.
	ActionAccountDeactivated = "account.deactivated"
	ActionAccountReactivated = "account.reactivated"
	// account.portiko_imported is written by `shortlinks portiko-import` (#0131)
	// once per user whose account was copied into the embedded Portiko provider.
	ActionAccountPortikoImported = "account.portiko_imported"

	// Credential lifecycle.
	ActionCredentialAdded   = "credential.added"
	ActionCredentialRevoked = "credential.revoked"

	// Session lifecycle. account.logout (above) revokes exactly one session by
	// its cookie token; session.revoked_all is the bulk "sign out everywhere"
	// action (#0094) that revokes every session for the account in one call. It
	// is deliberately not named account.* — it never touches the users row or
	// any passkey_credentials row, only sessions.
	ActionSessionsRevokedAll = "session.revoked_all"

	// API token lifecycle. Tokens are minted and revoked only from a browser
	// session (never by another token); actions taken WITH a token carry
	// via/api_token_id/api_token_name in their metadata (see WithAPIToken).
	ActionAPITokenCreated = "api_token.created"
	ActionAPITokenRevoked = "api_token.revoked"

	// Workspace lifecycle (#0201), written by the provisioning API: the actor is
	// NULL and user_id is the workspace.
	ActionWorkspaceCreated        = "workspace.created"
	ActionWorkspaceRenamed        = "workspace.renamed"
	ActionWorkspaceMembersChanged = "workspace.members_changed"
	ActionWorkspaceKeySet         = "workspace.key_set"
	ActionWorkspaceKeyEnded       = "workspace.key_ended"
	ActionWorkspaceSuspended      = "workspace.suspended"
	ActionWorkspaceResumed        = "workspace.resumed"
	ActionWorkspaceRemoved        = "workspace.removed"

	// Link lifecycle.
	ActionLinkCreated     = "link.created"
	ActionLinkDeactivated = "link.deactivated"
	ActionLinkReactivated = "link.reactivated"
	ActionLinkDenied      = "link.denied"
	// ActionLinkPurged (#0183) records a hard delete. Its metadata carries the
	// key, title and campaign, never the destination URL.
	ActionLinkPurged = "link.purged"

	// URL filter rule lifecycle.
	ActionURLFilterCreated = "url_filter.created"
	ActionURLFilterUpdated = "url_filter.updated"
	ActionURLFilterDeleted = "url_filter.deleted"

	// Settings.
	ActionSettingsUpdated = "settings.updated"

	// Public home page hero image (#0176). Metadata carries size, dimensions
	// and hash, never the image bytes.
	ActionHomeHeroUpdated = "home.hero.updated"
	ActionHomeHeroRemoved = "home.hero.removed"

	// Campaign lifecycle (#0098).
	ActionCampaignCreated = "campaign.created"
	ActionCampaignUpdated = "campaign.updated"
	ActionCampaignDeleted = "campaign.deleted"

	// Campaign link membership (#0099). Written by campaigns.Store's
	// AssignLinkToCampaign/UnassignLinkFromCampaign, in the same
	// WriteTx-in-transaction convention as the other campaign.* actions above
	// — see the doc comment on those methods for why assign/unassign follow
	// campaigns' convention rather than links' fire-and-forget Record.
	ActionCampaignLinkAssigned   = "campaign.link_assigned"
	ActionCampaignLinkUnassigned = "campaign.link_unassigned"
)

// Target-type constants are the canonical values written to
// audit_log.target_type. They mirror the PRD's enumerated entity kinds.
const (
	TargetLink       = "link"
	TargetUser       = "user"
	TargetCredential = "credential"
	TargetSettings   = "settings"
	TargetURLFilter  = "url_filter"
	TargetCampaign   = "campaign"
	TargetAPIToken   = "api_token"
	TargetSiteAsset  = "site_asset"
	TargetWorkspace  = "workspace"
)
