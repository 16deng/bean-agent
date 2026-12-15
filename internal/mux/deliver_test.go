package mux

import (
	"strings"
	"testing"
)

func TestFormatMainDeliverySummaryAndBackendRecord(t *testing.T) {
	s1 := FormatMainDeliverySummary(DeliveryReceipt{
		PlanID:   "plan-1",
		TaskID:   "api",
		Mode:     DeliveryWorkingTree,
		DiffStat: " api.go | 5 +++++\n 1 file changed, 5 insertions(+)",
	})
	if !strings.Contains(s1, "task=api landed=working_tree") || !strings.Contains(s1, "1 file changed") || !strings.HasSuffix(s1, "\n") {
		t.Fatalf("unexpected working_tree summary: %q", s1)
	}

	s2 := FormatMainDeliverySummary(DeliveryReceipt{
		PlanID: "plan-1",
		TaskID: "ui",
		Mode:   DeliveryBranch,
		Branch: "bean/plan-1/ui",
	})
	if !strings.Contains(s2, "task=ui landed=branch:bean/plan-1/ui") {
		t.Fatalf("unexpected branch summary: %q", s2)
	}

	b := NewMemoryDispatchBackend()
	if err := b.RecordDelivery(DeliveryReceipt{PlanID: "plan-1", TaskID: "api", Mode: DeliveryWorkingTree, SummarySent: true}); err != nil {
		t.Fatalf("RecordDelivery: %v", err)
	}
	got := b.Deliveries()
	if len(got) != 1 || got[0].TaskID != "api" || !got[0].SummarySent {
		t.Fatalf("Deliveries = %+v", got)
	}
}
