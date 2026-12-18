package plugin

import "fmt"

// Permission decides a call of a tool.
type Permission uint8

// Permissions. Unset defers to the next rule.
const (
	Unset Permission = iota
	Allow
	Ask
	Deny
)

// ParsePermission reads "allow", "ask" or "deny"; "" is Unset.
func ParsePermission(s string) (Permission, error) {
	switch s {
	case "":
		return Unset, nil
	case "allow":
		return Allow, nil
	case "ask":
		return Ask, nil
	case "deny":
		return Deny, nil
	}
	return Unset, fmt.Errorf("permission %q is not allow, ask or deny", s)
}

func (p Permission) String() string {
	switch p {
	case Allow:
		return "allow"
	case Ask:
		return "ask"
	case Deny:
		return "deny"
	}
	return ""
}

// MarshalText writes the permission's name.
func (p Permission) MarshalText() ([]byte, error) { return []byte(p.String()), nil }

// UnmarshalText reads a permission's name.
func (p *Permission) UnmarshalText(b []byte) error {
	v, err := ParsePermission(string(b))
	*p = v
	return err
}

// Rules are the permissions that decide one tool's calls, from the most
// specific down. The first that is set wins, except that the app's
// operator can always narrow: an app's Deny wins over everything, and an
// app's Ask wins over an install's Allow.
type Rules struct {
	// App is what the app's backend set for the tool, for every install.
	App Permission
	// Install is what the owner set for the tool.
	Install Permission
	// Version is the default the plugin's version declares.
	Version Permission
	// Default is the app's default for tools that declare none.
	Default Permission
}

// Decide returns the permission of a call.
func (r Rules) Decide() Permission {
	switch r.App {
	case Deny:
		return Deny
	case Ask:
		if r.Install != Deny {
			return Ask
		}
		return Deny
	}
	for _, p := range []Permission{r.Install, r.App, r.Version, r.Default} {
		if p != Unset {
			return p
		}
	}
	return Ask
}
