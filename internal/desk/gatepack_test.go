package desk

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/orchard-suite/platformkit/v3/change"

	"github.com/orchard-suite/dispatch/internal/changetest"
	"github.com/orchard-suite/dispatch/internal/config"
	"github.com/orchard-suite/dispatch/internal/notice"
	"github.com/orchard-suite/dispatch/internal/store"
)

// A gate pack in the shape the estate's judge reads: its kinds list is all
// the desk takes from it.
const shopPack = `
pack: shop-gate
version: 1.0.0
family: gate
kinds:
  - name: reads_key
    family: exposure
    means: A workload may now read one more key.
    unit: principals
  - name: halts
    family: disruption
    means: A line stops.
rules: []
`

func readsKey(subject change.Ref) change.Effect {
	return change.Effect{Kind: "reads_key", Subject: subject, Path: "create", Undo: "yes", Claim: change.Claim{From: "writer"}}
}

func TestAKindTheGatePackNamesIsTakenWithNoSettings(t *testing.T) {
	d := newDesk(t)
	ctx := context.Background()
	at := d.Now()
	c := changetest.New("orrery", "run-p1", []change.Ref{shopDB}, readsKey(shopDB))
	_, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(c.Stated(at)))
	var refused *RefusedEvent
	if !errors.As(err, &refused) || refused.Reason != "unknown_kind" {
		t.Fatalf("with no pack, the estate's kind is unknown: %v", err)
	}
	if err := d.UseGatePack([]byte(shopPack)); err != nil {
		t.Fatal(err)
	}
	kept, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(c.Stated(at), c.Routed(change.RouteNoOne, at), c.Ended(change.OutcomeOK, at.Add(time.Minute))))
	if err != nil || kept.Kept != 3 {
		t.Fatalf("with the pack it is taken: %+v %v", kept, err)
	}
	got, _ := d.Changes(ctx, store.ChangeFilter{Entities: []change.Ref{shopDB}})
	if len(got) != 1 || got[0].Route != change.RouteNoOne || len(got[0].Effects) != 1 || got[0].Effects[0].Kind != "reads_key" {
		t.Errorf("the change carries the pack's kind: %+v", got)
	}
}

func TestTheSettingsMayChangeOnlyAPackKindsWatch(t *testing.T) {
	d := newDesk(t)
	ctx := context.Background()
	if err := d.UseGatePack([]byte(shopPack)); err != nil {
		t.Fatal(err)
	}
	watched := config.Settings{Changes: &config.Changes{Kinds: []config.Kind{{Name: "halts", Family: change.FamilyDisruption, Means: "Stops.", Watch: "45m"}}}}
	ch, err := d.checkSettings(ctx, watched)
	if err != nil {
		t.Fatalf("a watch for a pack kind: %v", err)
	}
	kinds, err := config.KindsOver(d.pack, ch.apply.Kinds)
	if err != nil {
		t.Fatal(err)
	}
	if k, _ := kinds.Get("halts"); time.Duration(k.Watch) != 45*time.Minute || k.Means != "A line stops." {
		t.Errorf("the settings set the watch, the pack keeps the rest: %+v", k)
	}
	moved := config.Settings{Changes: &config.Changes{Kinds: []config.Kind{{Name: "reads_key", Family: change.FamilyDisruption, Means: "Stops.", Unit: "principals"}}}}
	if _, err := d.checkSettings(ctx, moved); !errors.Is(err, notice.ErrInvalid) {
		t.Errorf("a pack kind's family is the pack's: %v", err)
	}
}

func TestABadGatePackIsRefused(t *testing.T) {
	d := newDesk(t)
	if err := d.UseGatePack([]byte("kinds:\n  - name: stops\n    family: exposure\n    means: Not the suite's.\n")); err == nil {
		t.Error("a pack that changes a base kind's family is refused")
	}
}
