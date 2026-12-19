package contract

import "testing"

func TestNamedStatusesExistInContract(t *testing.T) {
	for _, s := range []string{AgentIdle, AgentCommunicating} {
		if !IsAgentStatus(s) {
			t.Errorf("konstanta AgentStatus %q tidak ada di contract.json", s)
		}
	}
	for _, s := range []string{TaskPending, TaskAwaitingApproval, TaskQueued, TaskRunning, TaskInReview, TaskBlocked, TaskCompleted, TaskFailed, TaskCancelled} {
		if !IsTaskStatus(s) {
			t.Errorf("konstanta TaskStatus %q tidak ada di contract.json", s)
		}
	}
	if len(TaskStatuses()) != 9 {
		t.Errorf("TaskStatus harus 9 nilai (ADR-004), ada %d", len(TaskStatuses()))
	}
}

func TestTransitionsMatchADR004(t *testing.T) {
	cases := []struct {
		from, to string
		ok       bool
	}{
		{TaskPending, TaskQueued, true},
		{TaskPending, TaskAwaitingApproval, true},
		{TaskAwaitingApproval, TaskQueued, true},
		{TaskQueued, TaskRunning, true},
		{TaskRunning, TaskInReview, true},
		{TaskInReview, TaskRunning, true},
		{TaskInReview, TaskCompleted, true},
		{TaskBlocked, TaskRunning, true},
		{TaskPending, TaskRunning, false},
		{TaskCompleted, TaskRunning, false},
		{TaskCancelled, TaskCancelled, false},
		{TaskQueued, TaskCompleted, false},
	}
	for _, c := range cases {
		if got := CanTransitionTask(c.from, c.to); got != c.ok {
			t.Errorf("CanTransitionTask(%s, %s) = %v, mau %v", c.from, c.to, got, c.ok)
		}
	}
	// Setiap status non-terminal harus bisa dibatalkan; status terminal tidak ke mana-mana.
	for _, s := range TaskStatuses() {
		if IsTerminalTaskStatus(s) {
			for _, to := range TaskStatuses() {
				if CanTransitionTask(s, to) {
					t.Errorf("status terminal %s tidak boleh pindah ke %s", s, to)
				}
			}
		} else if !CanTransitionTask(s, TaskCancelled) {
			t.Errorf("%s harus bisa dibatalkan", s)
		}
	}
}

func TestOfficeData(t *testing.T) {
	if !AgentStatusNeedsPeer(AgentCommunicating) || AgentStatusNeedsPeer(AgentIdle) {
		t.Error("hanya COMMUNICATING yang membawa peer (ADR-003)")
	}
	for _, d := range Desks() {
		if !IsDivision(d.Division) {
			t.Errorf("meja %d berdivisi tidak dikenal %q", d.Index, d.Division)
		}
	}
	if len(Dummies()) == 0 {
		t.Error("tidak ada slot dummy")
	}
	if DivisionLabel("tech") == "" {
		t.Error("label divisi kosong")
	}
}
