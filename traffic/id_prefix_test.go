package traffic

import (
	"strings"
	"testing"
	"time"
)

func TestTrafficIDPrefix(t *testing.T) {
	tr := &Traffic{}
	if err := tr.SetIDPrefix("task-42"); err != nil {
		t.Fatal(err)
	}
	id := tr.newExchangeID(time.Unix(123, 0))
	if !strings.HasPrefix(id, "task-42-123-") {
		t.Fatalf("prefixed id = %q", id)
	}
	if err := tr.SetIDPrefix("task-retest.42"); err != nil {
		t.Fatalf("valid task-shaped prefix rejected: %v", err)
	}
	if err := tr.SetIDPrefix("../bad"); err == nil {
		t.Fatal("unsafe prefix accepted")
	}
}
