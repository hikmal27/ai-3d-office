package db

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hikmal27/ai-3d-office/apps/api/internal/contract"
)

// Daftar CHECK di SQL harus sama dengan contract.json. Tes ini tidak butuh database: ia
// membaca teks migration, jadi drift ketahuan di `go test` biasa.
func TestCheckListsMatchContract(t *testing.T) {
	migs, err := Migrations()
	if err != nil || len(migs) == 0 {
		t.Fatalf("migration tidak terbaca: %v", err)
	}
	sql := migs[0].SQL
	list := func(column string) [][]string {
		re := regexp.MustCompile(`(?m)^\s+` + column + `\s+text[^\n]*CHECK \(` + column + ` IN \(([^)]*)\)\)`)
		var out [][]string
		for _, m := range re.FindAllStringSubmatch(sql, -1) {
			var vals []string
			for _, v := range strings.Split(m[1], ",") {
				vals = append(vals, strings.Trim(strings.TrimSpace(v), "'"))
			}
			out = append(out, vals)
		}
		return out
	}
	check := func(column string, want []string, minCount int) {
		t.Helper()
		got := list(column)
		if len(got) < minCount {
			t.Fatalf("CHECK untuk kolom %s ditemukan %d kali, mau minimal %d", column, len(got), minCount)
		}
		for _, g := range got {
			if !slices.Equal(g, want) {
				t.Errorf("CHECK %s = %v, contract.json = %v", column, g, want)
			}
		}
	}
	// role muncul di dua tabel: agents (role agent, dari kontrak) dan workspace_members
	// (role RBAC, milik Go). Masing-masing harus persis salah satu dari dua daftar itu.
	memberRoles := []string{"owner", "admin", "member", "viewer"}
	var sawAgentRole bool
	for _, r := range list("role") {
		switch {
		case slices.Equal(r, contract.Roles()):
			sawAgentRole = true
		case slices.Equal(r, memberRoles):
		default:
			t.Errorf("CHECK role %v bukan role agent (contract.json) maupun role RBAC", r)
		}
	}
	if !sawAgentRole {
		t.Errorf("CHECK agents.role tidak sama dengan contract.json %v", contract.Roles())
	}
	check("division", contract.Divisions(), 2) // departments, office_locations

	statuses := list("status")
	var sawAgent, sawTask bool
	for _, s := range statuses {
		switch {
		case slices.Equal(s, contract.AgentStatuses()):
			sawAgent = true
		case slices.Equal(s, contract.TaskStatuses()):
			sawTask = true
		}
	}
	if !sawAgent || !sawTask {
		t.Errorf("CHECK status agents/tasks tidak sama dengan contract.json (agent=%v task=%v)", sawAgent, sawTask)
	}
}

func TestMigrationsAreOrderedAndNamed(t *testing.T) {
	migs, _ := Migrations()
	re := regexp.MustCompile(`^\d{4}_[a-z0-9_]+$`)
	for i, m := range migs {
		if !re.MatchString(m.Version) {
			t.Errorf("nama migration %q harus NNNN_nama", m.Version)
		}
		if i > 0 && migs[i-1].Version >= m.Version {
			t.Errorf("urutan migration salah: %s sebelum %s", migs[i-1].Version, m.Version)
		}
	}
}
