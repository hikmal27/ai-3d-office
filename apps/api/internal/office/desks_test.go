package office

import (
	"testing"

	"github.com/hikmal27/ai-3d-office/apps/api/internal/contract"
)

func show(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

// AssignAll harus menghasilkan pembagian yang SAMA PERSIS dengan assignDesks() TypeScript.
// Fixture-nya dibangkitkan dari TS (npm run contract:export), bukan ditulis tangan.
func TestAssignAllMatchesTypeScript(t *testing.T) {
	fixtures := contract.DeskFixtures()
	if len(fixtures) == 0 {
		t.Fatal("contract.json tidak berisi fixture meja")
	}
	for _, f := range fixtures {
		got := AssignAll(f.Members)
		for name, want := range f.Expected {
			if show(got[name]) != show(want) {
				t.Errorf("%s: meja %s = %v, TypeScript = %v", f.Name, name, show(got[name]), show(want))
			}
		}
	}
}

func TestAssignOneKeepsExistingDesks(t *testing.T) {
	taken := map[int]bool{}
	for _, d := range contract.Desks() {
		if d.Division == "tech" {
			taken[d.Index] = true
		}
	}
	got := AssignOne(taken, contract.Member{Name: "baru", Division: "tech", Role: "backend"})
	if got == nil {
		t.Fatal("masih ada meja cadangan, tapi agent baru tidak mendapat meja")
	}
	if taken[*got] {
		t.Fatalf("agent baru diberi meja %d yang sudah terisi", *got)
	}
	d, _ := contract.DeskByIndex(*got)
	if d.Division != contract.OverflowOrder()[1] && d.Division != "tech" {
		t.Errorf("meja cadangan pertama setelah tech penuh harus dari %s, dapat %s", contract.OverflowOrder()[1], d.Division)
	}
}

func TestAssignOneRespectsCeoRoom(t *testing.T) {
	all := map[int]bool{}
	var ceoDesk int
	for _, d := range contract.Desks() {
		if d.Level == 1 {
			ceoDesk = d.Index
			continue
		}
		all[d.Index] = true
	}
	if got := AssignOne(all, contract.Member{Name: "x", Division: "exec", Role: "backend"}); got != nil {
		t.Errorf("role biasa tidak boleh duduk di ruang CEO, dapat meja %d", *got)
	}
	if got := AssignOne(all, contract.Member{Name: "y", Division: "exec", Role: "manager"}); got == nil || *got != ceoDesk {
		t.Errorf("manager harus mendapat meja CEO %d, dapat %v", ceoDesk, show(got))
	}
}
