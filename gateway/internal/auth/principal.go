package auth

import "strings"

// Role is what a person may do inside their workspace (assumption A3 in the
// Phase 8 plan). The order is demo < member < admin < owner: a route names the
// least role it needs, and every role above it passes too.
//
//   - demo: a shared, read-only sign-in. Reads, search and answers only.
//   - member: reads everything, uploads documents, asks and retrieves.
//   - admin: also manages agents, grants, tools, the model key, channels,
//     policies, API keys and members, deletes documents, approves and rejects.
//   - owner: also deletes the workspace and transfers ownership. One per workspace.
type Role string

const (
	RoleDemo   Role = "demo"
	RoleMember Role = "member"
	RoleAdmin  Role = "admin"
	RoleOwner  Role = "owner"
)

// Roles lists every role from least to most privileged.
var Roles = []Role{RoleDemo, RoleMember, RoleAdmin, RoleOwner}

func (r Role) rank() int {
	switch r {
	case RoleDemo:
		return 0
	case RoleMember:
		return 1
	case RoleAdmin:
		return 2
	case RoleOwner:
		return 3
	}
	return -1
}

// Valid is true for the four known roles.
func (r Role) Valid() bool { return r.rank() >= 0 }

// AtLeast is true when r may do what min may. An unknown role passes nothing.
func (r Role) AtLeast(min Role) bool { return r.Valid() && min.Valid() && r.rank() >= min.rank() }

// legacyMemberRoles are role claims minted before roles existed. The web app
// put "user" on every token; it means a plain member now.
var legacyMemberRoles = map[string]bool{"": true, "user": true}

// ParseRole reads a role claim. A token from before roles existed has no role
// claim, or "user": both are members. Any other unknown value is refused, so a
// typo in the web app fails closed instead of granting something.
func ParseRole(claim string) (Role, bool) {
	if legacyMemberRoles[claim] {
		return RoleMember, true
	}
	r := Role(strings.ToLower(claim))
	return r, r.Valid()
}

// Kind says which credential produced a Principal.
type Kind string

const (
	// KindHuman is a person's session token minted by the web app.
	KindHuman Kind = "human"
	// KindAPIKey is an admin API key (cdk_, Phase 8 W1 item 7). Its Subject is
	// "apikey:<id>" and its Role comes from the key's scope.
	KindAPIKey Kind = "apikey"
)

// MaxGroups caps the groups claim (contract K1). Extra groups are dropped,
// which can only narrow what the caller sees, never widen it.
const MaxGroups = 20

// maxClaimLen caps the free-text claims (name, email, a group slug).
const maxClaimLen = 200

// Principal is a verified human caller (or, later, an admin API key).
type Principal struct {
	Kind    Kind
	Subject string
	Role    Role
	// Tenant is the workspace the token was minted for. It is empty until the
	// user finishes onboarding. Every tenant-scoped query reads it from here,
	// never from request arguments.
	Tenant string
	// Groups the user belongs to inside the tenant, from the optional
	// "groups" claim. Chunks with a non-empty ACL need an overlap. Absent
	// means no groups: only unrestricted documents are visible.
	Groups []string
	// Name and Email are display values for audit rows and approvals. Either
	// may be empty (old tokens, demo sign-ins). Never use them for access.
	Name  string
	Email string
	// AdminCount is how many owners and admins the workspace has, from the
	// "admins" claim the web app adds when it mints the token. The
	// self-approval guard reads it: a sole admin may approve their own
	// agent's calls. 0 means unknown (an older token, an API key).
	AdminCount int
	// KeyID is the admin API key's id for KindAPIKey principals.
	KeyID string
	// CreatedBy is who made the key, for KindAPIKey principals: the person
	// it acts for (Person), or a tool such as mint-dev-token.
	CreatedBy string
	// CLIKey marks the short-lived key `conduit init` signs in with, which
	// can do less than other admin keys.
	CLIKey bool
}

// Person is who the caller acts for: the subject for a person, the key's
// creator for an API key. The self-approval checks compare it with the
// person behind the agent, so nobody approves their own agent's call through
// a key they made.
func (p Principal) Person() string {
	if p.Kind == KindAPIKey {
		return p.CreatedBy
	}
	return p.Subject
}

// IsDemo is true for the shared read-only demo sign-in.
func (p Principal) IsDemo() bool { return p.Role == RoleDemo }

// DisplayName is the best human label for the caller: name, then email, then
// the subject id.
func (p Principal) DisplayName() string {
	switch {
	case p.Name != "":
		return p.Name
	case p.Email != "":
		return p.Email
	}
	return p.Subject
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxClaimLen {
		return s[:maxClaimLen]
	}
	return s
}
