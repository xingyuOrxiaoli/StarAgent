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
