package apiserver

import (
	"context"
	"strconv"
	"testing"
	"time"
)

func TestQuotaScheduledAdmissionSelectsAccessPointFlow(t *testing.T) {
	controller, engine, _ := schedulingFixture(t, func(_ *quotaDeploymentFile, deployment *quotaSchedulingDeployment) {
		deployment.Routes = []quotaSchedulingRoute{{ResourceID: "tool", OperationID: "tools/call:search", FlowID: "shared"}, {ResourceID: "tool", OperationID: "tools/call:search", AccessPointID: "ide", FlowID: "protected"}}
	})
	for _, test := range []struct{ id, accessPoint, flow string }{{"direct", "", "shared"}, {"via-ide", "ide", "protected"}, {"via-other", "other", "shared"}} {
		demand := schedulingDemand(time.Now().UTC(), test.id)
		if test.accessPoint != "" {
			demand.Target.AccessPointID, demand.Target.CallerKind = test.accessPoint, "user"
		}
		if decision := schedulingAdmit(t, controller, engine, demand); !decision.Allowed {
			t.Fatal(test.id, decision)
		}
		status, err := controller.entries[schedulerCoordinate("tenant", "tool-capacity")].scheduler.Get(context.Background(), test.id)
		if err != nil || status.FlowID != test.flow {
			t.Fatalf("%s: flow %q, want %q (%v)", test.id, status.FlowID, test.flow, err)
		}
	}
	duplicate := schedulingDeployment(time.Now().UTC())
	duplicate.Routes = []quotaSchedulingRoute{{ResourceID: "tool", OperationID: "tools/call:search", AccessPointID: "ide", FlowID: "shared"}, {ResourceID: "tool", OperationID: "tools/call:search", AccessPointID: "ide", FlowID: "protected"}}
	if _, err := newQuotaScheduledAdmission([]quotaSchedulingDeployment{duplicate}); err == nil {
		t.Fatal("overlapping access-point routes accepted")
	}
}

// Include both lookups on the admission path. Durable queue work is separate.
func BenchmarkQuotaScheduledFlow(b *testing.B) {
	for _, count := range []int{1, 1024} {
		b.Run(strconv.Itoa(count)+"Routes", func(b *testing.B) {
			now := time.Now().UTC()
			deployment := schedulingDeployment(now)
			for i := 1; i < count; i++ {
				route := deployment.Routes[0]
				route.AccessPointID = "ap-" + strconv.Itoa(i)
				route.FlowID = "protected"
				deployment.Routes = append(deployment.Routes, route)
			}
			controller, err := newQuotaScheduledAdmission([]quotaSchedulingDeployment{deployment})
			if err != nil {
				b.Fatal(err)
			}
			demand := schedulingDemand(now, "request")
			want := deployment.Routes[count-1]
			demand.Target.AccessPointID = want.AccessPointID
			b.ReportAllocs()
			for b.Loop() {
				entry := controller.entries[schedulerCoordinate(demand.Context.TenantID, demand.Target.PoolID)]
				flow, err := entry.resolveFlow(demand, "team")
				if err != nil || flow != want.FlowID {
					b.Fatalf("flow %q, expected %q (%v)", flow, want.FlowID, err)
				}
			}
		})
	}
}

func TestQuotaScheduledFlowPrecedenceAndOverlap(t *testing.T) {
	now := time.Now().UTC()
	deployment := schedulingDeployment(now)
	base := deployment.Routes[0]
	narrow := base
	narrow.AccessPointID, narrow.FlowID = "ide", "protected"
	other := base
	other.PayerID = "other"
	deployment.Routes = []quotaSchedulingRoute{narrow, base, other}
	controller, err := newQuotaScheduledAdmission([]quotaSchedulingDeployment{deployment})
	if err != nil {
		t.Fatal(err)
	}
	deployment.Routes[0].FlowID = "shared"
	entry := controller.entries[schedulerCoordinate("tenant", "tool-capacity")]
	d := schedulingDemand(now, "test")
	d.Target.AccessPointID = "ide"
	for payer, want := range map[string]string{"team": "protected", "other": "shared"} {
		if flow, err := entry.resolveFlow(d, payer); err != nil || flow != want {
			t.Fatalf("payer %q got %q, want %q (%v)", payer, flow, want, err)
		}
	}
	if _, err := entry.resolveFlow(d, "unknown"); err == nil {
		t.Fatal("unconfigured payer matched a flow")
	}
	d.Target.Operation = "tools/call:other"
	if _, err := entry.resolveFlow(d, "team"); err == nil {
		t.Fatal("unconfigured operation matched a flow")
	}
	wildcard := narrow
	wildcard.PayerID = ""
	for _, routes := range [][]quotaSchedulingRoute{{narrow, wildcard}, {wildcard, narrow}, {narrow, narrow}} {
		deployment.Routes = routes
		if _, err := newQuotaScheduledAdmission([]quotaSchedulingDeployment{deployment}); err == nil {
			t.Fatal("accepted overlapping payer routes", routes)
		}
	}
}
