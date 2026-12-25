package store

import (
	"path/filepath"
	"testing"

	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

func TestStepIdempotencyAndReplay(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	req := contract.TaskRequest{TaskID: "t1", SessionID: "s1", Instruction: "填写表单"}
	if err := s.CreateTask(req); err != nil {
		t.Fatal(err)
	}
	step := contract.StepTrace{TaskID: "t1", StepSeq: 1, Phase: "act", TokensIn: 100}
	for i := 0; i < 3; i++ {
		if err := s.AppendStep(step); err != nil {
			t.Fatal(err)
		}
	}
	steps, err := s.Steps("t1")
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 1 || steps[0].TokensIn != 100 {
		t.Fatalf("expected 1 idempotent step, got %+v", steps)
	}
	if err := s.UpdateTaskStatus("t1", "succeeded", "ok"); err != nil {
		t.Fatal(err)
	}
}

func TestGetAndListTasks(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	for _, id := range []string{"t1", "t2", "t3"} {
		if err := s.CreateTask(contract.TaskRequest{TaskID: id, SessionID: "s1", Instruction: "任务 " + id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.UpdateTaskStatus("t2", contract.TaskSucceeded, "done"); err != nil {
		t.Fatal(err)
	}

	rec, err := s.GetTask("t2")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != contract.TaskSucceeded || rec.Result != "done" || rec.CreatedAt.IsZero() {
		t.Fatalf("unexpected task record: %+v", rec)
	}
	if _, err := s.GetTask("missing"); err == nil {
		t.Fatal("expected error for missing task")
	}

	list, err := s.ListTasks(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].TaskID == list[1].TaskID {
		t.Fatalf("expected 2 distinct recent tasks, got %+v", list)
	}
}

func TestSaveAndGetEvalRun(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.SaveEvalRun("run-1", "hybrid", map[string]any{"passed": 38}); err != nil {
		t.Fatal(err)
	}
	raw, err := s.GetEvalRun("run-1")
	if err != nil {
		t.Fatal(err)
	}
	if raw != `{"passed":38}` {
		t.Fatalf("unexpected report: %s", raw)
	}
}
