// Package office membagi meja dan menyiapkan slot office_locations.
package office

import (
	"cmp"
	"slices"

	"github.com/hikmal27/ai-3d-office/apps/api/internal/contract"
)

func allowed(m contract.Member, d contract.Desk) bool {
	return d.Level == 0 || contract.MayUseCeoRoom(m.Role)
}

func desksFor(div string) []contract.Desk {
	var out []contract.Desk
	for _, d := range contract.Desks() {
		if d.Division == div {
			out = append(out, d)
		}
	}
	slices.SortFunc(out, func(a, b contract.Desk) int { return cmp.Compare(a.Index, b.Index) })
	return out
}

func spareDesks() []contract.Desk {
	var out []contract.Desk
	for _, div := range contract.OverflowOrder() {
		out = append(out, desksFor(div)...)
	}
	return out
}

func byBusyThenName(a, b contract.Member) int {
	ab, bb := 1, 1
	if a.Busy {
		ab = 0
	}
	if b.Busy {
		bb = 0
	}
	if ab != bb {
		return ab - bb
	}
	return compareNames(a.Name, b.Name)
}

// compareNames meniru String.prototype.localeCompare untuk nama agent. Nama agent dibatasi
// ke [a-z0-9-] (validasi API dan CHECK di database). Untuk himpunan itu collation ICU
// bawaan mengurutkan tanda baca < angka < huruf, sama dengan urutan byte ASCII
// ('-'=0x2D < '0'=0x30 < 'a'=0x61). Fixture `name-order` (nama dengan '-' dan angka)
// menguji bahwa hasilnya sama dengan TypeScript.
func compareNames(a, b string) int { return cmp.Compare(a, b) }

// AssignAll adalah port langsung dari assignDesks() di apps/web/src/lib/office/layout.ts:
// tiap divisi mengisi mejanya sendiri lebih dulu (yang sibuk dulu, lalu urut nama), sisanya
// masuk meja cadangan menurut OverflowOrder. Hanya role ruang CEO yang boleh di lantai 1.
//
// Dipakai saat seed workspace kosong. Agent yang dibuat kemudian memakai AssignOne, supaya
// agent lama tidak pindah meja (lihat catatan "stabilitas meja" di docs/API-V1.md).
func AssignAll(members []contract.Member) map[string]*int {
	out := make(map[string]*int, len(members))
	free := map[int]bool{}
	for _, d := range contract.Desks() {
		free[d.Index] = true
	}
	var overflow []contract.Member
	for _, div := range []string{"exec", "tech", "growth", "content"} {
		var group []contract.Member
		for _, m := range members {
			if m.Division == div {
				group = append(group, m)
			}
		}
		slices.SortStableFunc(group, byBusyThenName)
		pool := desksFor(div)
		for _, m := range group {
			if d, ok := firstFree(pool, free, m); ok {
				delete(free, d.Index)
				out[m.Name] = intPtr(d.Index)
			} else {
				overflow = append(overflow, m)
			}
		}
	}
	slices.SortStableFunc(overflow, byBusyThenName)
	spare := spareDesks()
	for _, m := range overflow {
		if d, ok := firstFree(spare, free, m); ok {
			delete(free, d.Index)
			out[m.Name] = intPtr(d.Index)
		} else {
			out[m.Name] = nil
		}
	}
	return out
}

// AssignOne memilih meja untuk SATU agent baru tanpa memindahkan agent yang sudah duduk:
// meja divisinya dulu, lalu meja cadangan. nil bila semua meja yang boleh dipakai penuh.
func AssignOne(taken map[int]bool, m contract.Member) *int {
	free := map[int]bool{}
	for _, d := range contract.Desks() {
		if !taken[d.Index] {
			free[d.Index] = true
		}
	}
	if d, ok := firstFree(desksFor(m.Division), free, m); ok {
		return intPtr(d.Index)
	}
	if d, ok := firstFree(spareDesks(), free, m); ok {
		return intPtr(d.Index)
	}
	return nil
}

func firstFree(pool []contract.Desk, free map[int]bool, m contract.Member) (contract.Desk, bool) {
	for _, d := range pool {
		if free[d.Index] && allowed(m, d) {
			return d, true
		}
	}
	return contract.Desk{}, false
}

func intPtr(i int) *int { return &i }
