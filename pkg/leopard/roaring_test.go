package leopard_test

import (
	"math"
	"math/rand/v2"
	"testing"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/leopard"
)

func TestRoaringBoundaryAndContainerPairs(t *testing.T) {
	// Explicit uint16 boundaries: 0, 4095, 4096, 65535, full 65536-run, math.MaxUint32
	b := leopard.NewBitmap()
	b.Add(0)
	b.Add(4095)
	b.Add(4096)
	b.Add(65535)
	b.Add(math.MaxUint32)
	if b.Cardinality() != 5 {
		t.Fatalf("cardinality = %d, want 5", b.Cardinality())
	}
	for _, v := range []uint32{0, 4095, 4096, 65535, math.MaxUint32} {
		if !b.Contains(v) {
			t.Fatalf("missing boundary value %d", v)
		}
	}

	// Full 65536-element chunk (run container length=65535 without uint16 wraparound)
	full := leopard.NewBitmap()
	full.AddRange(0, 65535)
	full.Optimize()
	if full.Cardinality() != 65536 {
		t.Fatalf("full chunk cardinality = %d, want 65536", full.Cardinality())
	}
	if !full.Contains(0) || !full.Contains(65535) || full.Contains(65536) {
		t.Fatal("full chunk membership mismatch")
	}

	// Test all 9 container-pair combinations (Array, Bitmap, Run) x (Array, Bitmap, Run)
	mkArray := func(offset uint32) *leopard.Bitmap {
		bm := leopard.NewBitmap()
		for i := uint32(0); i < 100; i++ {
			bm.Add(offset + i*7)
		}
		return bm
	}
	mkBitmap := func(offset uint32) *leopard.Bitmap {
		bm := leopard.NewBitmap()
		for i := uint32(0); i < 10000; i++ {
			bm.Add(offset + i*3)
		}
		return bm
	}
	mkRun := func(lo, hi uint32) *leopard.Bitmap {
		bm := leopard.NewBitmap()
		bm.AddRange(lo, hi)
		bm.Optimize()
		return bm
	}

	pairs := [][2]*leopard.Bitmap{
		{mkArray(0), mkArray(0)},
		{mkArray(0), mkBitmap(0)},
		{mkArray(0), mkRun(100, 500)},
		{mkBitmap(0), mkArray(0)},
		{mkBitmap(0), mkBitmap(0)},
		{mkBitmap(0), mkRun(100, 500)},
		{mkRun(100, 500), mkArray(0)},
		{mkRun(100, 500), mkBitmap(0)},
		{mkRun(100, 500), mkRun(400, 900)},
	}
	for i, p := range pairs {
		a, c := p[0], p[1]
		inter := a.And(c)
		if a.Intersects(c) != !inter.IsEmpty() {
			t.Fatalf("pair %d: Intersects=%v but And.IsEmpty=%v", i, a.Intersects(c), inter.IsEmpty())
		}
		// Binary round-trip
		raw, err := a.MarshalBinary()
		if err != nil {
			t.Fatalf("pair %d MarshalBinary failed: %v", i, err)
		}
		var dec leopard.Bitmap
		if err := dec.UnmarshalBinary(raw); err != nil {
			t.Fatalf("pair %d UnmarshalBinary failed: %v", i, err)
		}
		if dec.Cardinality() != a.Cardinality() || dec.AndNot(a).Cardinality() != 0 || a.AndNot(&dec).Cardinality() != 0 {
			t.Fatalf("pair %d binary round-trip mismatch", i)
		}
	}
}

func TestRoaringDifferentialOracle(t *testing.T) {
	rng := rand.New(rand.NewPCG(42, 99))
	a := leopard.NewBitmap()
	b := leopard.NewBitmap()
	refA := make(map[uint32]struct{})
	refB := make(map[uint32]struct{})

	// 10,000 random mutations spanning multiple chunks and container thresholds (including > 4096)
	for step := 0; step < 10000; step++ {
		var val uint32
		switch step % 4 {
		case 0:
			val = uint32(rng.IntN(9000)) // triggers array -> bitmap transition (> 4096)
		case 1:
			val = 65536 + uint32(rng.IntN(1024)) // second chunk
		case 2:
			val = (3 << 16) + uint32(rng.IntN(256))
		default:
			val = uint32(rng.IntN(65536))
		}
		op := rng.IntN(6)
		switch op {
		case 0, 1:
			a.Add(val)
			refA[val] = struct{}{}
		case 2:
			a.Remove(val)
			delete(refA, val)
		case 3, 4:
			b.Add(val)
			refB[val] = struct{}{}
		case 5:
			b.Remove(val)
			delete(refB, val)
		}
		if step%1000 == 0 {
			a.Optimize()
			b.Optimize()
			if a.Cardinality() != uint64(len(refA)) {
				t.Fatalf("step %d: A card=%d want %d", step, a.Cardinality(), len(refA))
			}
			if b.Cardinality() != uint64(len(refB)) {
				t.Fatalf("step %d: B card=%d want %d", step, b.Cardinality(), len(refB))
			}
			refInter := false
			for k := range refA {
				if _, ok := refB[k]; ok {
					refInter = true
					break
				}
			}
			if a.Intersects(b) != refInter {
				t.Fatalf("step %d: Intersects=%v want %v", step, a.Intersects(b), refInter)
			}
		}
	}

	// Verify exact set equality for And, Or, AndNot
	andBM := a.And(b)
	andCount := uint64(0)
	for k := range refA {
		if _, ok := refB[k]; ok {
			andCount++
			if !andBM.Contains(k) {
				t.Fatalf("And missing %d", k)
			}
		}
	}
	if andBM.Cardinality() != andCount {
		t.Fatalf("And card=%d want %d", andBM.Cardinality(), andCount)
	}

	orBM := a.Clone()
	orBM.Or(b)
	unionMap := make(map[uint32]struct{}, len(refA)+len(refB))
	for k := range refA {
		unionMap[k] = struct{}{}
	}
	for k := range refB {
		unionMap[k] = struct{}{}
	}
	if orBM.Cardinality() != uint64(len(unionMap)) {
		t.Fatalf("Or card=%d want %d", orBM.Cardinality(), len(unionMap))
	}

	diffBM := a.AndNot(b)
	diffCount := uint64(0)
	for k := range refA {
		if _, ok := refB[k]; !ok {
			diffCount++
			if !diffBM.Contains(k) {
				t.Fatalf("AndNot missing %d", k)
			}
		}
	}
	if diffBM.Cardinality() != diffCount {
		t.Fatalf("AndNot card=%d want %d", diffBM.Cardinality(), diffCount)
	}
}

func TestRoaringIntersectsZeroAlloc(t *testing.T) {
	a := leopard.NewBitmap()
	b := leopard.NewBitmap()
	for i := uint32(0); i < 6000; i += 2 {
		a.Add(i)
	}
	for i := uint32(1); i < 6000; i += 2 {
		b.Add(i)
	}
	b.Add(5998)
	a.Optimize()
	b.Optimize()

	allocs := testing.AllocsPerRun(1000, func() {
		if !a.Intersects(b) {
			t.Fatal("expected intersection")
		}
	})
	if allocs != 0 {
		t.Fatalf("Intersects allocated %.1f times/op, want 0", allocs)
	}
}
