package domain

import (
	"reflect"
	"testing"
)

func TestNormalizeMixRoles(t *testing.T) {
	got := NormalizeMixRoles([]MixRole{RoleRoam, "JUNGLE", RoleRoam, "invalid", RoleMid})
	want := []MixRole{RoleJungle, RoleMid, RoleRoam}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("NormalizeMixRoles = %v, want %v", got, want)
	}
	if got := NormalizeMixRoles([]MixRole{"bogus"}); len(got) != 0 {
		t.Errorf("invalid roles produced %v, want empty", got)
	}
}

func TestFormatMixRolesFillAndSubset(t *testing.T) {
	if got := FormatMixRolesCompact(AllMixRoles()); got != "🌟 Филл" {
		t.Errorf("all 5 compact = %q, want 🌟 Филл", got)
	}
	if got := FormatMixRolesText(AllMixRoles()); got != "🌟 Филл (все 5 ролей)" {
		t.Errorf("all 5 text = %q, want 🌟 Филл (все 5 ролей)", got)
	}
	subset := []MixRole{RoleEXP, RoleJungle}
	if got := FormatMixRolesCompact(subset); got != "🌲⚔️" {
		t.Errorf("subset compact = %q, want 🌲⚔️", got)
	}
	if got := FormatMixRolesText(subset); got != "🌲 Лес, ⚔️ Эксп" {
		t.Errorf("subset text = %q, want 🌲 Лес, ⚔️ Эксп", got)
	}
}
