// Package contract memuat kontrak bersama frontend ↔ Go dari contract.json.
//
// contract.json DIBANGKITKAN dari TypeScript (apps/web/scripts/export-contract.ts) dan
// diperiksa di CI (npm run contract:check), jadi daftar status, transisi task, role,
// divisi, dan meja di sini tidak mungkin berbeda dari yang dipakai frontend.
// Jangan menyalin nilai-nilai ini ke kode Go dengan tangan: baca dari paket ini.
package contract

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
)

//go:embed contract.json
var raw []byte

// Desk adalah satu meja di kantor 3D, cukup untuk membagi meja dan menaruh avatar.
type Desk struct {
	Index      int     `json:"index"`
	Division   string  `json:"division"`
	Seat       string  `json:"seat"`
	Level      int     `json:"level"`
	SeatX      float64 `json:"seat_x"`
	SeatZ      float64 `json:"seat_z"`
	SeatFacing float64 `json:"seat_facing"`
}

// Dummy adalah slot office_locations pengisi ruangan (ADR-006).
type Dummy struct {
	SlotID      string  `json:"slot_id"`
	DisplayName string  `json:"display_name"`
	Division    string  `json:"division"`
	X           float64 `json:"x"`
	Z           float64 `json:"z"`
	Level       int     `json:"level"`
	Facing      float64 `json:"facing"`
	Activity    string  `json:"activity"`
	Anchored    bool    `json:"anchored"`
}

// Member adalah masukan kebijakan meja.
type Member struct {
	Name     string `json:"name"`
	Division string `json:"division"`
	Role     string `json:"role"`
	Busy     bool   `json:"busy"`
}

// DeskFixture adalah keluaran assignDesks TypeScript untuk satu masukan.
type DeskFixture struct {
	Name     string          `json:"name"`
	Members  []Member        `json:"members"`
	Expected map[string]*int `json:"expected"`
}

type document struct {
	AgentDivisions        []string            `json:"agent_divisions"`
	DivisionLabels        map[string]string   `json:"division_labels"`
	AgentRoles            []string            `json:"agent_roles"`
	AgentStatuses         []string            `json:"agent_statuses"`
	AgentStatusesWithPeer []string            `json:"agent_statuses_with_peer"`
	TaskStatuses          []string            `json:"task_statuses"`
	TerminalTaskStatuses  []string            `json:"terminal_task_statuses"`
	TaskTransitions       map[string][]string `json:"task_transitions"`
	EventTypes            []string            `json:"event_types"`
	Office                struct {
		CeoRoomRoles  []string `json:"ceo_room_roles"`
		OverflowOrder []string `json:"overflow_order"`
		Desks         []Desk   `json:"desks"`
		Dummies       []Dummy  `json:"dummies"`
	} `json:"office"`
	Fixtures struct {
		DeskAssignment []DeskFixture `json:"desk_assignment"`
	} `json:"fixtures"`
}

var doc = mustLoad()

func mustLoad() document {
	var d document
	if err := json.Unmarshal(raw, &d); err != nil {
		panic(fmt.Sprintf("contract.json tidak valid: %v", err))
	}
	if len(d.AgentStatuses) == 0 || len(d.TaskStatuses) == 0 || len(d.Office.Desks) == 0 {
		panic("contract.json tidak lengkap: jalankan npm run contract:export di apps/web")
	}
	return d
}

// Status agent dan task yang dipakai kode Go dengan nama. Nilainya diperiksa terhadap
// contract.json di contract_test.go, jadi salah ketik di sini gagal di tes.
const (
	AgentIdle          = "IDLE"
	AgentCommunicating = "COMMUNICATING"

	TaskPending          = "PENDING"
	TaskAwaitingApproval = "AWAITING_APPROVAL"
	TaskQueued           = "QUEUED"
	TaskRunning          = "RUNNING"
	TaskInReview         = "IN_REVIEW"
	TaskBlocked          = "BLOCKED"
	TaskCompleted        = "COMPLETED"
	TaskFailed           = "FAILED"
	TaskCancelled        = "CANCELLED"
)

func Divisions() []string             { return slices.Clone(doc.AgentDivisions) }
func DivisionLabel(div string) string { return doc.DivisionLabels[div] }
func Roles() []string                 { return slices.Clone(doc.AgentRoles) }
func AgentStatuses() []string         { return slices.Clone(doc.AgentStatuses) }
func TaskStatuses() []string          { return slices.Clone(doc.TaskStatuses) }
func Desks() []Desk                   { return slices.Clone(doc.Office.Desks) }
func Dummies() []Dummy                { return slices.Clone(doc.Office.Dummies) }
func OverflowOrder() []string         { return slices.Clone(doc.Office.OverflowOrder) }
func DeskFixtures() []DeskFixture     { return slices.Clone(doc.Fixtures.DeskAssignment) }

func IsDivision(s string) bool    { return slices.Contains(doc.AgentDivisions, s) }
func IsRole(s string) bool        { return slices.Contains(doc.AgentRoles, s) }
func IsAgentStatus(s string) bool { return slices.Contains(doc.AgentStatuses, s) }
func IsTaskStatus(s string) bool  { return slices.Contains(doc.TaskStatuses, s) }

// IsEventType: tipe event agent_events harus terdaftar di kontrak (EVENT_TYPES di TypeScript).
func IsEventType(s string) bool { return slices.Contains(doc.EventTypes, s) }

// AgentStatusNeedsPeer: status yang wajib membawa peer_agent_id (ADR-003).
func AgentStatusNeedsPeer(s string) bool { return slices.Contains(doc.AgentStatusesWithPeer, s) }

// IsTerminalTaskStatus: COMPLETED, FAILED, CANCELLED (ADR-004).
func IsTerminalTaskStatus(s string) bool { return slices.Contains(doc.TerminalTaskStatuses, s) }

// CanTransitionTask: satu-satunya penentu transisi task yang sah (ADR-004).
func CanTransitionTask(from, to string) bool {
	return slices.Contains(doc.TaskTransitions[from], to)
}

// MayUseCeoRoom: role yang boleh menempati meja di ruang CEO (lantai 1).
func MayUseCeoRoom(role string) bool { return slices.Contains(doc.Office.CeoRoomRoles, role) }

// DeskByIndex mencari meja; ok=false bila tidak ada.
func DeskByIndex(i int) (Desk, bool) {
	for _, d := range doc.Office.Desks {
		if d.Index == i {
			return d, true
		}
	}
	return Desk{}, false
}

// DeskSlotID adalah slot office_locations milik sebuah meja: `dummy:<divisi>:<meja>`,
// sama dengan id dummy di dummy-roster.ts, sehingga agent menggantikan dummy di mejanya.
func DeskSlotID(d Desk) string { return fmt.Sprintf("dummy:%s:%d", d.Division, d.Index) }
