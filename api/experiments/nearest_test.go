package experiments

import "testing"

func TestMeasureAgreementByPositionAndRank(t *testing.T) {
	exact := []neighbor{{ID: 1, VesselID: 101}, {ID: 2, VesselID: 101}, {ID: 3, VesselID: 102}}
	ranked := []neighbor{{ID: 2, VesselID: 101}, {ID: 1, VesselID: 101}, {ID: 3, VesselID: 102}}
	if got := rankAgainstExact(exact, ranked); got != (agreement{Overlap: 3, SameRank: 1, ExactSize: 3}) {
		t.Fatalf("different order: %+v", got)
	}
	if ranked[0].ExactRank != 2 || ranked[1].ExactRank != 1 {
		t.Fatalf("incorrect exact ranks: %+v", ranked)
	}
	if got := rankAgainstExact(exact, []neighbor{{ID: 4, VesselID: 101}}); got != (agreement{ExactSize: 3}) {
		t.Fatalf("returned a different position for the same vessel: %+v", got)
	}
	if got := rankAgainstExact(nil, nil); got != (agreement{}) {
		t.Fatalf("empty dataset: %+v", got)
	}
}
