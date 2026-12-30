// Package leopard implements a zero-dependency pure-Go Roaring Bitmap and a
// Zanzibar Leopard-style transitive userset index with immutable RCU snapshots.
package leopard

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"sort"
)

const (
	maxArrayCardinality = 4096
	bitmapWords         = 1024 // 1024 * 64 = 65536 bits
	maxBinaryChunks     = 65536
)

var (
	errCorruptBitmap = errors.New("corrupt roaring bitmap binary encoding")
)

type containerKind uint8

const (
	kindArray containerKind = iota + 1
	kindBitmap
	kindRun
)

type run16 struct {
	start  uint16
	length uint16 // inclusive count - 1 (0 => 1 elem, 65535 => all 65536 elems)
}

type container interface {
	kind() containerKind
	cardinality() int
	contains(v uint16) bool
	add(v uint16) (container, bool)
	remove(v uint16) (container, bool)
	clone() container
	optimize() container
	forEach(hi uint32, fn func(uint32) bool) bool
}

// arrayContainer stores sorted uint16 values (cardinality <= 4096).
type arrayContainer struct {
	vals []uint16
}

func (a *arrayContainer) kind() containerKind { return kindArray }
func (a *arrayContainer) cardinality() int    { return len(a.vals) }

func (a *arrayContainer) contains(v uint16) bool {
	i := sort.Search(len(a.vals), func(i int) bool { return a.vals[i] >= v })
	return i < len(a.vals) && a.vals[i] == v
}

func (a *arrayContainer) add(v uint16) (container, bool) {
	i := sort.Search(len(a.vals), func(i int) bool { return a.vals[i] >= v })
	if i < len(a.vals) && a.vals[i] == v {
		return a, false
	}
	if len(a.vals) >= maxArrayCardinality {
		bm := a.toBitmap()
		return bm.add(v)
	}
	a.vals = append(a.vals, 0)
	copy(a.vals[i+1:], a.vals[i:])
	a.vals[i] = v
	return a, true
}

func (a *arrayContainer) remove(v uint16) (container, bool) {
	i := sort.Search(len(a.vals), func(i int) bool { return a.vals[i] >= v })
	if i >= len(a.vals) || a.vals[i] != v {
		return a, false
	}
	copy(a.vals[i:], a.vals[i+1:])
	a.vals = a.vals[:len(a.vals)-1]
	return a, true
}

func (a *arrayContainer) clone() container {
	cp := make([]uint16, len(a.vals))
	copy(cp, a.vals)
	return &arrayContainer{vals: cp}
}

func (a *arrayContainer) toBitmap() *bitmapContainer {
	bm := &bitmapContainer{card: len(a.vals)}
	for _, v := range a.vals {
		bm.words[v>>6] |= 1 << (v & 63)
	}
	return bm
}

func (a *arrayContainer) optimize() container {
	if len(a.vals) == 0 {
		return a
	}
	runs := 1
	for i := 1; i < len(a.vals); i++ {
		if uint32(a.vals[i]) != uint32(a.vals[i-1])+1 {
			runs++
		}
	}
	// Run container uses 4 bytes/run vs 2 bytes/elem in arrayContainer.
	if runs*2 < len(a.vals) {
		rc := &runContainer{runs: make([]run16, 0, runs)}
		start := a.vals[0]
		prev := start
		for i := 1; i < len(a.vals); i++ {
			cur := a.vals[i]
			if uint32(cur) == uint32(prev)+1 {
				prev = cur
			} else {
				rc.runs = append(rc.runs, run16{start: start, length: prev - start})
				start = cur
				prev = cur
			}
		}
		rc.runs = append(rc.runs, run16{start: start, length: prev - start})
		return rc
	}
	return a
}

func (a *arrayContainer) forEach(hi uint32, fn func(uint32) bool) bool {
	for _, v := range a.vals {
		if !fn(hi | uint32(v)) {
			return false
		}
	}
	return true
}

// bitmapContainer stores a dense 65536-bit bitset (cardinality > 4096).
type bitmapContainer struct {
	words [bitmapWords]uint64
	card  int
}

func (b *bitmapContainer) kind() containerKind { return kindBitmap }
func (b *bitmapContainer) cardinality() int    { return b.card }

func (b *bitmapContainer) contains(v uint16) bool {
	return (b.words[v>>6] & (1 << (v & 63))) != 0
}

func (b *bitmapContainer) add(v uint16) (container, bool) {
	w := v >> 6
	mask := uint64(1) << (v & 63)
	if (b.words[w] & mask) != 0 {
		return b, false
	}
	b.words[w] |= mask
	b.card++
	return b, true
}

func (b *bitmapContainer) remove(v uint16) (container, bool) {
	w := v >> 6
	mask := uint64(1) << (v & 63)
	if (b.words[w] & mask) == 0 {
		return b, false
	}
	b.words[w] &^= mask
	b.card--
	if b.card <= maxArrayCardinality {
		return b.toArray(), true
	}
	return b, true
}

func (b *bitmapContainer) clone() container {
	cp := *b
	return &cp
}

func (b *bitmapContainer) toArray() *arrayContainer {
	vals := make([]uint16, 0, b.card)
	for i := 0; i < bitmapWords; i++ {
		w := b.words[i]
		base := uint16(i << 6)
		for w != 0 {
			tz := uint16(bits.TrailingZeros64(w))
			vals = append(vals, base+tz)
			w &= w - 1
		}
	}
	return &arrayContainer{vals: vals}
}

func (b *bitmapContainer) optimize() container {
	if b.card <= maxArrayCardinality {
		return b.toArray().optimize()
	}
	// Count contiguous 1-bit runs without allocating.
	runs := 0
	prevBit := uint64(0)
	for i := 0; i < bitmapWords; i++ {
		w := b.words[i]
		starts := w &^ ((w << 1) | prevBit)
		runs += bits.OnesCount64(starts)
		prevBit = w >> 63
	}
	// Bitmap uses 8192 bytes; run container uses 4 bytes per run.
	if runs < 2048 {
		rc := &runContainer{runs: make([]run16, 0, runs)}
		inRun := false
		var start uint16
		for i := 0; i < bitmapWords; i++ {
			w := b.words[i]
			base := uint32(i << 6)
			if w == 0 {
				if inRun {
					rc.runs = append(rc.runs, run16{start: start, length: uint16(base-1) - start})
					inRun = false
				}
				continue
			}
			if w == math.MaxUint64 {
				if !inRun {
					start = uint16(base)
					inRun = true
				}
				continue
			}
			for bit := uint32(0); bit < 64; bit++ {
				set := (w & (1 << bit)) != 0
				pos := uint16(base + bit)
				if set && !inRun {
					start = pos
					inRun = true
				} else if !set && inRun {
					rc.runs = append(rc.runs, run16{start: start, length: (pos - 1) - start})
					inRun = false
				}
			}
		}
		if inRun {
			rc.runs = append(rc.runs, run16{start: start, length: math.MaxUint16 - start})
		}
		return rc
	}
	return b
}

func (b *bitmapContainer) forEach(hi uint32, fn func(uint32) bool) bool {
	for i := 0; i < bitmapWords; i++ {
		w := b.words[i]
		base := hi | uint32(i<<6)
		for w != 0 {
			tz := uint32(bits.TrailingZeros64(w))
			if !fn(base + tz) {
				return false
			}
			w &= w - 1
		}
	}
	return true
}

// runContainer stores sorted, disjoint, non-adjacent inclusive intervals [start, start+length].
type runContainer struct {
	runs []run16
}

func (r *runContainer) kind() containerKind { return kindRun }

func (r *runContainer) cardinality() int {
	total := 0
	for _, seg := range r.runs {
		total += int(seg.length) + 1
	}
	return total
}

func (r *runContainer) contains(v uint16) bool {
	// Find first run whose end >= v.
	i := sort.Search(len(r.runs), func(i int) bool {
		return uint32(r.runs[i].start)+uint32(r.runs[i].length) >= uint32(v)
	})
	return i < len(r.runs) && r.runs[i].start <= v
}

func (r *runContainer) add(v uint16) (container, bool) {
	if r.contains(v) {
		return r, false
	}
	// Find insertion point by start.
	i := sort.Search(len(r.runs), func(i int) bool { return r.runs[i].start > v })
	mergeLeft := i > 0 && uint32(r.runs[i-1].start)+uint32(r.runs[i-1].length)+1 == uint32(v)
	mergeRight := i < len(r.runs) && uint32(v)+1 == uint32(r.runs[i].start)

	switch {
	case mergeLeft && mergeRight:
		r.runs[i-1].length = uint16(uint32(r.runs[i-1].length) + 1 + uint32(r.runs[i].length) + 1)
		copy(r.runs[i:], r.runs[i+1:])
		r.runs = r.runs[:len(r.runs)-1]
	case mergeLeft:
		r.runs[i-1].length++
	case mergeRight:
		r.runs[i].start = v
		r.runs[i].length++
	default:
		r.runs = append(r.runs, run16{})
		copy(r.runs[i+1:], r.runs[i:])
		r.runs[i] = run16{start: v, length: 0}
	}
	return r, true
}

func (r *runContainer) remove(v uint16) (container, bool) {
	i := sort.Search(len(r.runs), func(i int) bool {
		return uint32(r.runs[i].start)+uint32(r.runs[i].length) >= uint32(v)
	})
	if i >= len(r.runs) || r.runs[i].start > v {
		return r, false
	}
	seg := r.runs[i]
	end := uint16(uint32(seg.start) + uint32(seg.length))
	switch {
	case seg.length == 0:
		copy(r.runs[i:], r.runs[i+1:])
		r.runs = r.runs[:len(r.runs)-1]
	case v == seg.start:
		r.runs[i].start++
		r.runs[i].length--
	case v == end:
		r.runs[i].length--
	default:
		// Split run into [seg.start, v-1] and [v+1, end].
		left := run16{start: seg.start, length: (v - 1) - seg.start}
		right := run16{start: v + 1, length: end - (v + 1)}
		r.runs = append(r.runs, run16{})
		copy(r.runs[i+2:], r.runs[i+1:])
		r.runs[i] = left
		r.runs[i+1] = right
	}
	return r, true
}

func (r *runContainer) clone() container {
	cp := make([]run16, len(r.runs))
	copy(cp, r.runs)
	return &runContainer{runs: cp}
}

func (r *runContainer) toBitmap() *bitmapContainer {
	bm := &bitmapContainer{}
	for _, seg := range r.runs {
		start := uint32(seg.start)
		end := start + uint32(seg.length)
		setBitRange(&bm.words, start, end)
		bm.card += int(seg.length) + 1
	}
	return bm
}

func (r *runContainer) toArray() *arrayContainer {
	card := r.cardinality()
	vals := make([]uint16, 0, card)
	for _, seg := range r.runs {
		end := uint32(seg.start) + uint32(seg.length)
		for v := uint32(seg.start); v <= end; v++ {
			vals = append(vals, uint16(v))
		}
	}
	return &arrayContainer{vals: vals}
}

func (r *runContainer) optimize() container {
	card := r.cardinality()
	if card <= maxArrayCardinality && card < len(r.runs)*2 {
		return r.toArray()
	}
	if card > maxArrayCardinality && len(r.runs) >= 2048 {
		return r.toBitmap()
	}
	return r
}

func (r *runContainer) forEach(hi uint32, fn func(uint32) bool) bool {
	for _, seg := range r.runs {
		end := uint32(seg.start) + uint32(seg.length)
		for v := uint32(seg.start); v <= end; v++ {
			if !fn(hi | v) {
				return false
			}
		}
	}
	return true
}

func setBitRange(words *[bitmapWords]uint64, lo, hi uint32) {
	wLo := lo >> 6
	wHi := hi >> 6
	bLo := lo & 63
	bHi := hi & 63
	if wLo == wHi {
		mask := (uint64(math.MaxUint64) << bLo) & (uint64(math.MaxUint64) >> (63 - bHi))
		words[wLo] |= mask
		return
	}
	words[wLo] |= uint64(math.MaxUint64) << bLo
	for w := wLo + 1; w < wHi; w++ {
		words[w] = math.MaxUint64
	}
	words[wHi] |= uint64(math.MaxUint64) >> (63 - bHi)
}

func bitmapRangeHasBit(words *[bitmapWords]uint64, lo, hi uint32) bool {
	wLo := lo >> 6
	wHi := hi >> 6
	bLo := lo & 63
	bHi := hi & 63
	if wLo == wHi {
		mask := (uint64(math.MaxUint64) << bLo) & (uint64(math.MaxUint64) >> (63 - bHi))
		return (words[wLo] & mask) != 0
	}
	if (words[wLo] & (uint64(math.MaxUint64) << bLo)) != 0 {
		return true
	}
	for w := wLo + 1; w < wHi; w++ {
		if words[w] != 0 {
			return true
		}
	}
	return (words[wHi] & (uint64(math.MaxUint64) >> (63 - bHi))) != 0
}

// Zero-allocation container intersection across all 9 container-pair combinations.
func containerIntersects(a, b container) bool {
	switch ca := a.(type) {
	case *arrayContainer:
		switch cb := b.(type) {
		case *arrayContainer:
			return arrayIntersectsArray(ca.vals, cb.vals)
		case *bitmapContainer:
			for _, v := range ca.vals {
				if cb.contains(v) {
					return true
				}
			}
			return false
		case *runContainer:
			return arrayIntersectsRun(ca.vals, cb.runs)
		}
	case *bitmapContainer:
		switch cb := b.(type) {
		case *arrayContainer:
			for _, v := range cb.vals {
				if ca.contains(v) {
					return true
				}
			}
			return false
		case *bitmapContainer:
			for i := 0; i < bitmapWords; i++ {
				if (ca.words[i] & cb.words[i]) != 0 {
					return true
				}
			}
			return false
		case *runContainer:
			for _, seg := range cb.runs {
				if bitmapRangeHasBit(&ca.words, uint32(seg.start), uint32(seg.start)+uint32(seg.length)) {
					return true
				}
			}
			return false
		}
	case *runContainer:
		switch cb := b.(type) {
		case *arrayContainer:
			return arrayIntersectsRun(cb.vals, ca.runs)
		case *bitmapContainer:
			for _, seg := range ca.runs {
				if bitmapRangeHasBit(&cb.words, uint32(seg.start), uint32(seg.start)+uint32(seg.length)) {
					return true
				}
			}
			return false
		case *runContainer:
			return runIntersectsRun(ca.runs, cb.runs)
		}
	}
	return false
}

func arrayIntersectsArray(a, b []uint16) bool {
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			return true
		case a[i] < b[j]:
			i++
		default:
			j++
		}
	}
	return false
}

func arrayIntersectsRun(vals []uint16, runs []run16) bool {
	i, j := 0, 0
	for i < len(vals) && j < len(runs) {
		v := uint32(vals[i])
		rStart := uint32(runs[j].start)
		rEnd := rStart + uint32(runs[j].length)
		switch {
		case v < rStart:
			i++
		case v > rEnd:
			j++
		default:
			return true
		}
	}
	return false
}

func runIntersectsRun(a, b []run16) bool {
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		aStart := uint32(a[i].start)
		aEnd := aStart + uint32(a[i].length)
		bStart := uint32(b[j].start)
		bEnd := bStart + uint32(b[j].length)
		switch {
		case aEnd < bStart:
			i++
		case bEnd < aStart:
			j++
		default:
			return true
		}
	}
	return false
}

func toBitmapContainer(c container) *bitmapContainer {
	switch x := c.(type) {
	case *bitmapContainer:
		return x
	case *arrayContainer:
		return x.toBitmap()
	case *runContainer:
		return x.toBitmap()
	default:
		return &bitmapContainer{}
	}
}

func containerOr(a, b container) container {
	// Fast path for two small arrays.
	if aa, okA := a.(*arrayContainer); okA {
		if ab, okB := b.(*arrayContainer); okB && len(aa.vals)+len(ab.vals) <= maxArrayCardinality {
			merged := make([]uint16, 0, len(aa.vals)+len(ab.vals))
			i, j := 0, 0
			for i < len(aa.vals) && j < len(ab.vals) {
				switch {
				case aa.vals[i] < ab.vals[j]:
					merged = append(merged, aa.vals[i])
					i++
				case ab.vals[j] < aa.vals[i]:
					merged = append(merged, ab.vals[j])
					j++
				default:
					merged = append(merged, aa.vals[i])
					i++
					j++
				}
			}
			merged = append(merged, aa.vals[i:]...)
			merged = append(merged, ab.vals[j:]...)
			return &arrayContainer{vals: merged}
		}
	}
	ba := toBitmapContainer(a).clone().(*bitmapContainer)
	switch cb := b.(type) {
	case *arrayContainer:
		for _, v := range cb.vals {
			ba.add(v)
		}
	case *bitmapContainer:
		card := 0
		for i := 0; i < bitmapWords; i++ {
			ba.words[i] |= cb.words[i]
			card += bits.OnesCount64(ba.words[i])
		}
		ba.card = card
	case *runContainer:
		for _, seg := range cb.runs {
			setBitRange(&ba.words, uint32(seg.start), uint32(seg.start)+uint32(seg.length))
		}
		card := 0
		for i := 0; i < bitmapWords; i++ {
			card += bits.OnesCount64(ba.words[i])
		}
		ba.card = card
	}
	if ba.card <= maxArrayCardinality {
		return ba.toArray()
	}
	return ba
}

func containerAnd(a, b container) container {
	if aa, okA := a.(*arrayContainer); okA {
		if ab, okB := b.(*arrayContainer); okB {
			var out []uint16
			i, j := 0, 0
			for i < len(aa.vals) && j < len(ab.vals) {
				switch {
				case aa.vals[i] == ab.vals[j]:
					out = append(out, aa.vals[i])
					i++
					j++
				case aa.vals[i] < ab.vals[j]:
					i++
				default:
					j++
				}
			}
			if len(out) == 0 {
				return nil
			}
			return &arrayContainer{vals: out}
		}
	}
	ba := toBitmapContainer(a)
	bb := toBitmapContainer(b)
	res := &bitmapContainer{}
	card := 0
	for i := 0; i < bitmapWords; i++ {
		w := ba.words[i] & bb.words[i]
		res.words[i] = w
		card += bits.OnesCount64(w)
	}
	res.card = card
	if card == 0 {
		return nil
	}
	if card <= maxArrayCardinality {
		return res.toArray()
	}
	return res
}

func containerAndNot(a, b container) container {
	ba := toBitmapContainer(a)
	bb := toBitmapContainer(b)
	res := &bitmapContainer{}
	card := 0
	for i := 0; i < bitmapWords; i++ {
		w := ba.words[i] &^ bb.words[i]
		res.words[i] = w
		card += bits.OnesCount64(w)
	}
	res.card = card
	if card == 0 {
		return nil
	}
	if card <= maxArrayCardinality {
		return res.toArray()
	}
	return res
}

type chunk struct {
	hi uint16
	c  container
}

// Bitmap is a compressed 32-bit Roaring Bitmap supporting sparse array, dense bitmap,
// and contiguous run containers with zero-allocation intersection checks.
type Bitmap struct {
	chunks []chunk
}

// NewBitmap creates an empty Roaring Bitmap.
func NewBitmap() *Bitmap {
	return &Bitmap{}
}

func (bm *Bitmap) findChunk(hi uint16) (int, bool) {
	i := sort.Search(len(bm.chunks), func(i int) bool { return bm.chunks[i].hi >= hi })
	if i < len(bm.chunks) && bm.chunks[i].hi == hi {
		return i, true
	}
	return i, false
}

// IsEmpty reports whether the bitmap contains zero elements.
func (bm *Bitmap) IsEmpty() bool {
	return bm == nil || len(bm.chunks) == 0
}

// Cardinality returns the exact number of elements in the bitmap.
func (bm *Bitmap) Cardinality() uint64 {
	if bm == nil {
		return 0
	}
	var total uint64
	for _, ch := range bm.chunks {
		total += uint64(ch.c.cardinality())
	}
	return total
}

// Contains reports whether x is present in the bitmap.
func (bm *Bitmap) Contains(x uint32) bool {
	if bm == nil || len(bm.chunks) == 0 {
		return false
	}
	hi := uint16(x >> 16)
	i, found := bm.findChunk(hi)
	if !found {
		return false
	}
	return bm.chunks[i].c.contains(uint16(x))
}

// Add inserts x into the bitmap and reports whether x was newly added.
func (bm *Bitmap) Add(x uint32) bool {
	hi := uint16(x >> 16)
	lo := uint16(x)
	i, found := bm.findChunk(hi)
	if found {
		nc, added := bm.chunks[i].c.add(lo)
		bm.chunks[i].c = nc
		return added
	}
	bm.chunks = append(bm.chunks, chunk{})
	copy(bm.chunks[i+1:], bm.chunks[i:])
	bm.chunks[i] = chunk{hi: hi, c: &arrayContainer{vals: []uint16{lo}}}
	return true
}

// AddRange inserts all values in the inclusive interval [lo, hi].
func (bm *Bitmap) AddRange(lo, hi uint32) {
	if lo > hi {
		return
	}
	hiStart := uint16(lo >> 16)
	hiEnd := uint16(hi >> 16)
	for curHi := uint32(hiStart); curHi <= uint32(hiEnd); curHi++ {
		segLo := uint16(0)
		if curHi == uint32(hiStart) {
			segLo = uint16(lo)
		}
		segHi := uint16(math.MaxUint16)
		if curHi == uint32(hiEnd) {
			segHi = uint16(hi)
		}
		rc := &runContainer{runs: []run16{{start: segLo, length: segHi - segLo}}}
		idx, found := bm.findChunk(uint16(curHi))
		if !found {
			bm.chunks = append(bm.chunks, chunk{})
			copy(bm.chunks[idx+1:], bm.chunks[idx:])
			bm.chunks[idx] = chunk{hi: uint16(curHi), c: rc}
		} else {
			bm.chunks[idx].c = containerOr(bm.chunks[idx].c, rc)
		}
	}
}

// Remove deletes x from the bitmap and reports whether x was present.
func (bm *Bitmap) Remove(x uint32) bool {
	if bm == nil || len(bm.chunks) == 0 {
		return false
	}
	hi := uint16(x >> 16)
	i, found := bm.findChunk(hi)
	if !found {
		return false
	}
	nc, removed := bm.chunks[i].c.remove(uint16(x))
	if !removed {
		return false
	}
	if nc.cardinality() == 0 {
		copy(bm.chunks[i:], bm.chunks[i+1:])
		bm.chunks = bm.chunks[:len(bm.chunks)-1]
	} else {
		bm.chunks[i].c = nc
	}
	return true
}

// Optimize converts each container to its most compact representation (array, bitmap, or run).
func (bm *Bitmap) Optimize() {
	if bm == nil {
		return
	}
	for i := range bm.chunks {
		bm.chunks[i].c = bm.chunks[i].c.optimize()
	}
}

// Clone returns an independent deep copy of bm.
func (bm *Bitmap) Clone() *Bitmap {
	if bm == nil || len(bm.chunks) == 0 {
		return NewBitmap()
	}
	out := &Bitmap{chunks: make([]chunk, len(bm.chunks))}
	for i, ch := range bm.chunks {
		out.chunks[i] = chunk{hi: ch.hi, c: ch.c.clone()}
	}
	return out
}

// Intersects reports whether bm and other share at least one element, with zero heap allocations.
func (bm *Bitmap) Intersects(other *Bitmap) bool {
	if bm == nil || other == nil || len(bm.chunks) == 0 || len(other.chunks) == 0 {
		return false
	}
	i, j := 0, 0
	for i < len(bm.chunks) && j < len(other.chunks) {
		ha := bm.chunks[i].hi
		hb := other.chunks[j].hi
		switch {
		case ha < hb:
			i++
		case hb < ha:
			j++
		default:
			if containerIntersects(bm.chunks[i].c, other.chunks[j].c) {
				return true
			}
			i++
			j++
		}
	}
	return false
}

// Or mutates bm in place to contain the union of bm and other.
func (bm *Bitmap) Or(other *Bitmap) {
	if other == nil || len(other.chunks) == 0 {
		return
	}
	if len(bm.chunks) == 0 {
		bm.chunks = other.Clone().chunks
		return
	}
	merged := make([]chunk, 0, len(bm.chunks)+len(other.chunks))
	i, j := 0, 0
	for i < len(bm.chunks) && j < len(other.chunks) {
		ha := bm.chunks[i].hi
		hb := other.chunks[j].hi
		switch {
		case ha < hb:
			merged = append(merged, bm.chunks[i])
			i++
		case hb < ha:
			merged = append(merged, chunk{hi: hb, c: other.chunks[j].c.clone()})
			j++
		default:
			merged = append(merged, chunk{hi: ha, c: containerOr(bm.chunks[i].c, other.chunks[j].c)})
			i++
			j++
		}
	}
	for ; i < len(bm.chunks); i++ {
		merged = append(merged, bm.chunks[i])
	}
	for ; j < len(other.chunks); j++ {
		merged = append(merged, chunk{hi: other.chunks[j].hi, c: other.chunks[j].c.clone()})
	}
	bm.chunks = merged
}

// And returns a new Bitmap containing the intersection of bm and other.
func (bm *Bitmap) And(other *Bitmap) *Bitmap {
	out := NewBitmap()
	if bm == nil || other == nil || len(bm.chunks) == 0 || len(other.chunks) == 0 {
		return out
	}
	i, j := 0, 0
	for i < len(bm.chunks) && j < len(other.chunks) {
		ha := bm.chunks[i].hi
		hb := other.chunks[j].hi
		switch {
		case ha < hb:
			i++
		case hb < ha:
			j++
		default:
			if c := containerAnd(bm.chunks[i].c, other.chunks[j].c); c != nil {
				out.chunks = append(out.chunks, chunk{hi: ha, c: c})
			}
			i++
			j++
		}
	}
	return out
}

// AndNot returns a new Bitmap containing elements in bm that are not in other.
func (bm *Bitmap) AndNot(other *Bitmap) *Bitmap {
	out := NewBitmap()
	if bm == nil || len(bm.chunks) == 0 {
		return out
	}
	if other == nil || len(other.chunks) == 0 {
		return bm.Clone()
	}
	i, j := 0, 0
	for i < len(bm.chunks) && j < len(other.chunks) {
		ha := bm.chunks[i].hi
		hb := other.chunks[j].hi
		switch {
		case ha < hb:
			out.chunks = append(out.chunks, chunk{hi: ha, c: bm.chunks[i].c.clone()})
			i++
		case hb < ha:
			j++
		default:
			if c := containerAndNot(bm.chunks[i].c, other.chunks[j].c); c != nil {
				out.chunks = append(out.chunks, chunk{hi: ha, c: c})
			}
			i++
			j++
		}
	}
	for ; i < len(bm.chunks); i++ {
		out.chunks = append(out.chunks, chunk{hi: bm.chunks[i].hi, c: bm.chunks[i].c.clone()})
	}
	return out
}

// ForEach invokes fn for every element in ascending order until fn returns false.
func (bm *Bitmap) ForEach(fn func(uint32) bool) {
	if bm == nil {
		return
	}
	for _, ch := range bm.chunks {
		if !ch.c.forEach(uint32(ch.hi)<<16, fn) {
			return
		}
	}
}

// MarshalBinary encodes bm into a compact versioned little-endian binary stream.
func (bm *Bitmap) MarshalBinary() ([]byte, error) {
	var buf []byte
	buf = append(buf, 'R', 'B', 'M', 1) // magic + format version
	num := uint32(0)
	if bm != nil {
		num = uint32(len(bm.chunks))
	}
	buf = binary.LittleEndian.AppendUint32(buf, num)
	if bm == nil {
		return buf, nil
	}
	for _, ch := range bm.chunks {
		buf = binary.LittleEndian.AppendUint16(buf, ch.hi)
		buf = append(buf, byte(ch.c.kind()))
		switch c := ch.c.(type) {
		case *arrayContainer:
			buf = binary.LittleEndian.AppendUint16(buf, uint16(len(c.vals)))
			for _, v := range c.vals {
				buf = binary.LittleEndian.AppendUint16(buf, v)
			}
		case *bitmapContainer:
			buf = binary.LittleEndian.AppendUint32(buf, uint32(c.card))
			for i := 0; i < bitmapWords; i++ {
				buf = binary.LittleEndian.AppendUint64(buf, c.words[i])
			}
		case *runContainer:
			buf = binary.LittleEndian.AppendUint16(buf, uint16(len(c.runs)))
			for _, seg := range c.runs {
				buf = binary.LittleEndian.AppendUint16(buf, seg.start)
				buf = binary.LittleEndian.AppendUint16(buf, seg.length)
			}
		default:
			return nil, fmt.Errorf("%w: unknown container kind %d", errCorruptBitmap, ch.c.kind())
		}
	}
	return buf, nil
}

// UnmarshalBinary decodes a Roaring Bitmap produced by MarshalBinary.
func (bm *Bitmap) UnmarshalBinary(data []byte) error {
	if len(data) < 8 || data[0] != 'R' || data[1] != 'B' || data[2] != 'M' || data[3] != 1 {
		return fmt.Errorf("%w: invalid header", errCorruptBitmap)
	}
	numChunks := binary.LittleEndian.Uint32(data[4:8])
	if numChunks > maxBinaryChunks {
		return fmt.Errorf("%w: chunk count %d exceeds %d", errCorruptBitmap, numChunks, maxBinaryChunks)
	}
	pos := 8
	chunks := make([]chunk, 0, numChunks)
	for i := uint32(0); i < numChunks; i++ {
		if pos+3 > len(data) {
			return fmt.Errorf("%w: truncated chunk header", errCorruptBitmap)
		}
		hi := binary.LittleEndian.Uint16(data[pos : pos+2])
		kind := containerKind(data[pos+2])
		pos += 3
		if i > 0 && hi <= chunks[i-1].hi {
			return fmt.Errorf("%w: chunks not strictly sorted", errCorruptBitmap)
		}
		switch kind {
		case kindArray:
			if pos+2 > len(data) {
				return fmt.Errorf("%w: truncated array length", errCorruptBitmap)
			}
			n := int(binary.LittleEndian.Uint16(data[pos : pos+2]))
			pos += 2
			if n == 0 || n > maxArrayCardinality || pos+n*2 > len(data) {
				return fmt.Errorf("%w: invalid array container length %d", errCorruptBitmap, n)
			}
			vals := make([]uint16, n)
			for j := 0; j < n; j++ {
				vals[j] = binary.LittleEndian.Uint16(data[pos : pos+2])
				pos += 2
				if j > 0 && vals[j] <= vals[j-1] {
					return fmt.Errorf("%w: array values not strictly sorted", errCorruptBitmap)
				}
			}
			chunks = append(chunks, chunk{hi: hi, c: &arrayContainer{vals: vals}})
		case kindBitmap:
			if pos+4+bitmapWords*8 > len(data) {
				return fmt.Errorf("%w: truncated bitmap container", errCorruptBitmap)
			}
			pos += 4 // skip stored card; recompute authoritatively below
			bc := &bitmapContainer{}
			card := 0
			for w := 0; w < bitmapWords; w++ {
				bc.words[w] = binary.LittleEndian.Uint64(data[pos : pos+8])
				pos += 8
				card += bits.OnesCount64(bc.words[w])
			}
			bc.card = card
			if card == 0 {
				return fmt.Errorf("%w: empty bitmap container", errCorruptBitmap)
			}
			chunks = append(chunks, chunk{hi: hi, c: bc})
		case kindRun:
			if pos+2 > len(data) {
				return fmt.Errorf("%w: truncated run count", errCorruptBitmap)
			}
			n := int(binary.LittleEndian.Uint16(data[pos : pos+2]))
			pos += 2
			if n == 0 || pos+n*4 > len(data) {
				return fmt.Errorf("%w: invalid run container count %d", errCorruptBitmap, n)
			}
			runs := make([]run16, n)
			for j := 0; j < n; j++ {
				start := binary.LittleEndian.Uint16(data[pos : pos+2])
				length := binary.LittleEndian.Uint16(data[pos+2 : pos+4])
				pos += 4
				if uint32(start)+uint32(length) > math.MaxUint16 {
					return fmt.Errorf("%w: run overflows uint16", errCorruptBitmap)
				}
				if j > 0 && uint32(runs[j-1].start)+uint32(runs[j-1].length)+1 >= uint32(start) {
					return fmt.Errorf("%w: overlapping or adjacent runs", errCorruptBitmap)
				}
				runs[j] = run16{start: start, length: length}
			}
			chunks = append(chunks, chunk{hi: hi, c: &runContainer{runs: runs}})
		default:
			return fmt.Errorf("%w: unknown container kind %d", errCorruptBitmap, kind)
		}
	}
	if pos != len(data) {
		return fmt.Errorf("%w: trailing bytes (%d)", errCorruptBitmap, len(data)-pos)
	}
	bm.chunks = chunks
	return nil
}
