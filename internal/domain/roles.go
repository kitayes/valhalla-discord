package domain

import "strings"

// MixRole is one of the five MLBB lanes/positions a player can queue for in mixes.
type MixRole string

const (
	RoleJungle MixRole = "jungle"
	RoleGold   MixRole = "gold"
	RoleMid    MixRole = "mid"
	RoleEXP    MixRole = "exp"
	RoleRoam   MixRole = "roam"
)

var canonicalMixRoles = [...]MixRole{
	RoleJungle,
	RoleGold,
	RoleMid,
	RoleEXP,
	RoleRoam,
}

// AllMixRoles returns all five roles in canonical display order.
func AllMixRoles() []MixRole {
	out := make([]MixRole, len(canonicalMixRoles))
	copy(out, canonicalMixRoles[:])
	return out
}

// ParseMixRole parses a role identifier (case-insensitive).
func ParseMixRole(raw string) (MixRole, bool) {
	switch MixRole(strings.ToLower(strings.TrimSpace(raw))) {
	case RoleJungle:
		return RoleJungle, true
	case RoleGold:
		return RoleGold, true
	case RoleMid:
		return RoleMid, true
	case RoleEXP:
		return RoleEXP, true
	case RoleRoam:
		return RoleRoam, true
	default:
		return "", false
	}
}

// NormalizeMixRoles deduplicates, drops unknown values, and sorts roles into
// canonical display order.
func NormalizeMixRoles(in []MixRole) []MixRole {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[MixRole]bool, len(canonicalMixRoles))
	for _, r := range in {
		if parsed, ok := ParseMixRole(string(r)); ok {
			seen[parsed] = true
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]MixRole, 0, len(seen))
	for _, r := range canonicalMixRoles {
		if seen[r] {
			out = append(out, r)
		}
	}
	return out
}

// HasMixRole reports whether target is in roles.
func HasMixRole(roles []MixRole, target MixRole) bool {
	for _, r := range roles {
		if r == target {
			return true
		}
	}
	return false
}

// Label returns the short Russian lane name.
func (r MixRole) Label() string {
	switch r {
	case RoleJungle:
		return "Лес"
	case RoleGold:
		return "Голд"
	case RoleMid:
		return "Мид"
	case RoleEXP:
		return "Эксп"
	case RoleRoam:
		return "Роум"
	default:
		return string(r)
	}
}

// Emoji returns the role icon used in Discord embeds and buttons.
func (r MixRole) Emoji() string {
	switch r {
	case RoleJungle:
		return "🌲"
	case RoleGold:
		return "🏹"
	case RoleMid:
		return "🔮"
	case RoleEXP:
		return "⚔️"
	case RoleRoam:
		return "🛡️"
	default:
		return "🎮"
	}
}

// Display returns "emoji label", e.g. "🌲 Лес".
func (r MixRole) Display() string {
	return r.Emoji() + " " + r.Label()
}

// FormatMixRolesCompact renders roles compactly for pool/draft lines.
func FormatMixRolesCompact(roles []MixRole) string {
	norm := NormalizeMixRoles(roles)
	if len(norm) == 0 {
		return "—"
	}
	if len(norm) == len(canonicalMixRoles) {
		return "🌟 Филл"
	}
	var sb strings.Builder
	for _, r := range norm {
		sb.WriteString(r.Emoji())
	}
	return sb.String()
}

// FormatMixRolesText renders roles with labels, e.g. "🌲 Лес, ⚔️ Эксп" or "🌟 Филл (все 5)".
func FormatMixRolesText(roles []MixRole) string {
	norm := NormalizeMixRoles(roles)
	if len(norm) == 0 {
		return "—"
	}
	if len(norm) == len(canonicalMixRoles) {
		return "🌟 Филл (все 5 ролей)"
	}
	parts := make([]string, len(norm))
	for i, r := range norm {
		parts[i] = r.Display()
	}
	return strings.Join(parts, ", ")
}
