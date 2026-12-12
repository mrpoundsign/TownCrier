// Package hrtf provides an embedded full-360° 24 kHz diffuse-field-equalized (DFE)
// MIT KEMAR HRIR table and onset-aligned bilinear interpolation for binaural spatial audio synthesis.
package hrtf

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"fmt"
	"math"
	"sort"
	"sync"
)

//go:embed kemar_24k.bin
var kemar24kBin []byte

const (
	kemarMagic      = "TCKH"
	kemarMinAzDeg   = -180.0
	kemarMaxAzDeg   = 180.0
	kemarMinElevDeg = -30.0
	kemarMaxElevDeg = 40.0
)

type azEntry struct {
	azDeg int
	left  []float32
	right []float32
}

type elevSlice struct {
	elevDeg int
	entries []azEntry
}

type kemarDataset struct {
	sampleRate int
	tapCount   int
	elevations []elevSlice
}

var (
	datasetOnce sync.Once
	datasetVal  *kemarDataset
	datasetErr  error
)

func loadDataset() (*kemarDataset, error) {
	datasetOnce.Do(func() {
		datasetVal, datasetErr = decodeDataset(kemar24kBin)
	})
	return datasetVal, datasetErr
}

func decodeDataset(raw []byte) (*kemarDataset, error) {
	r := bytes.NewReader(raw)
	var magic [4]byte
	if _, err := r.Read(magic[:]); err != nil {
		return nil, fmt.Errorf("read magic: %w", err)
	}
	if string(magic[:]) != kemarMagic {
		return nil, fmt.Errorf("unexpected KEMAR binary magic %q", string(magic[:]))
	}

	var version uint16
	var sampleRate uint32
	var tapCount uint16
	var scale float32
	var numElev uint16
	if err := binary.Read(r, binary.LittleEndian, &version); err != nil {
		return nil, fmt.Errorf("read version: %w", err)
	}
	if version != 1 {
		return nil, fmt.Errorf("unsupported KEMAR binary version %d", version)
	}
	if err := binary.Read(r, binary.LittleEndian, &sampleRate); err != nil {
		return nil, fmt.Errorf("read sample rate: %w", err)
	}
	if err := binary.Read(r, binary.LittleEndian, &tapCount); err != nil {
		return nil, fmt.Errorf("read tap count: %w", err)
	}
	if err := binary.Read(r, binary.LittleEndian, &scale); err != nil {
		return nil, fmt.Errorf("read scale: %w", err)
	}
	if err := binary.Read(r, binary.LittleEndian, &numElev); err != nil {
		return nil, fmt.Errorf("read elevation count: %w", err)
	}
	if sampleRate == 0 || tapCount == 0 || numElev == 0 {
		return nil, fmt.Errorf("invalid KEMAR header (sr=%d taps=%d elev=%d)", sampleRate, tapCount, numElev)
	}

	taps := int(tapCount)
	elevs := make([]elevSlice, int(numElev))
	buf := make([]int16, taps)

	for i := range int(numElev) {
		var elevDeg int16
		var numAz uint16
		if err := binary.Read(r, binary.LittleEndian, &elevDeg); err != nil {
			return nil, fmt.Errorf("read elevation %d: %w", i, err)
		}
		if err := binary.Read(r, binary.LittleEndian, &numAz); err != nil {
			return nil, fmt.Errorf("read azimuth count at elev %d: %w", elevDeg, err)
		}
		entries := make([]azEntry, int(numAz))
		for j := range int(numAz) {
			var azDeg int16
			if err := binary.Read(r, binary.LittleEndian, &azDeg); err != nil {
				return nil, fmt.Errorf("read azimuth at elev %d index %d: %w", elevDeg, j, err)
			}
			if err := binary.Read(r, binary.LittleEndian, buf); err != nil {
				return nil, fmt.Errorf("read left IR at elev %d az %d: %w", elevDeg, azDeg, err)
			}
			left := make([]float32, taps)
			for k, q := range buf {
				left[k] = float32(q) * scale
			}
			if err := binary.Read(r, binary.LittleEndian, buf); err != nil {
				return nil, fmt.Errorf("read right IR at elev %d az %d: %w", elevDeg, azDeg, err)
			}
			right := make([]float32, taps)
			for k, q := range buf {
				right[k] = float32(q) * scale
			}
			entries[j] = azEntry{
				azDeg: int(azDeg),
				left:  left,
				right: right,
			}
		}
		elevs[i] = elevSlice{
			elevDeg: int(elevDeg),
			entries: entries,
		}
	}

	return &kemarDataset{
		sampleRate: int(sampleRate),
		tapCount:   taps,
		elevations: elevs,
	}, nil
}

// SampleRate returns the sample rate (in Hz) of the embedded KEMAR HRIR dataset.
func SampleRate() int {
	ds, err := loadDataset()
	if err != nil {
		return 24000
	}
	return ds.sampleRate
}

// TapCount returns the number of impulse-response taps per ear in the embedded dataset.
func TapCount() int {
	ds, err := loadDataset()
	if err != nil {
		return 72
	}
	return ds.tapCount
}

// Interpolate returns onset-aligned bilinearly interpolated Left and Right DFE HRIRs
// at SampleRate() for the requested 3D position.
// AzimuthDeg wraps into [-180, 180] (negative = Left, 0 = Front, positive = Right, ±180 = Back).
// ElevationDeg is clamped to [-30, 40].
func Interpolate(azimuthDeg, elevationDeg float32) (left, right []float32) {
	ds, err := loadDataset()
	if err != nil {
		panic(fmt.Sprintf("hrtf: failed to decode embedded KEMAR dataset: %v", err))
	}

	az := math.Mod(float64(azimuthDeg), 360.0)
	if az > kemarMaxAzDeg {
		az -= 360.0
	} else if az < kemarMinAzDeg {
		az += 360.0
	}

	el := float64(elevationDeg)
	if el < kemarMinElevDeg {
		el = kemarMinElevDeg
	} else if el > kemarMaxElevDeg {
		el = kemarMaxElevDeg
	}

	mirrorLeft := false
	if az < 0 {
		mirrorLeft = true
		az = -az
	}

	elLo, elHi, elT := bracketElevations(ds.elevations, el)
	lLo, rLo := interpolateAzimuthPair(elLo.entries, az)
	if elLo.elevDeg == elHi.elevDeg || elT <= 0 {
		left, right = lLo, rLo
	} else {
		lHi, rHi := interpolateAzimuthPair(elHi.entries, az)
		left = blendAlignedIR(lLo, lHi, elT)
		right = blendAlignedIR(rLo, rHi, elT)
	}

	if mirrorLeft {
		return right, left
	}
	return left, right
}

func bracketElevations(elevs []elevSlice, el float64) (lo, hi elevSlice, t float64) {
	n := len(elevs)
	if el <= float64(elevs[0].elevDeg) {
		return elevs[0], elevs[0], 0
	}
	if el >= float64(elevs[n-1].elevDeg) {
		return elevs[n-1], elevs[n-1], 0
	}
	idx := sort.Search(n, func(i int) bool {
		return float64(elevs[i].elevDeg) >= el
	})
	if idx < n && float64(elevs[idx].elevDeg) == el {
		return elevs[idx], elevs[idx], 0
	}
	lo = elevs[idx-1]
	hi = elevs[idx]
	span := float64(hi.elevDeg - lo.elevDeg)
	if span <= 0 {
		return lo, lo, 0
	}
	return lo, hi, (el - float64(lo.elevDeg)) / span
}

func interpolateAzimuthPair(entries []azEntry, az float64) (left, right []float32) {
	n := len(entries)
	if n == 0 {
		return nil, nil
	}
	if az <= float64(entries[0].azDeg) {
		return append([]float32(nil), entries[0].left...), append([]float32(nil), entries[0].right...)
	}
	if az >= float64(entries[n-1].azDeg) {
		return append([]float32(nil), entries[n-1].left...), append([]float32(nil), entries[n-1].right...)
	}
	idx := sort.Search(n, func(i int) bool {
		return float64(entries[i].azDeg) >= az
	})
	if idx < n && float64(entries[idx].azDeg) == az {
		return append([]float32(nil), entries[idx].left...), append([]float32(nil), entries[idx].right...)
	}
	lo := entries[idx-1]
	hi := entries[idx]
	span := float64(hi.azDeg - lo.azDeg)
	if span <= 0 {
		return append([]float32(nil), lo.left...), append([]float32(nil), lo.right...)
	}
	t := (az - float64(lo.azDeg)) / span
	return blendAlignedIR(lo.left, hi.left, t), blendAlignedIR(lo.right, hi.right, t)
}

func blendAlignedIR(a, b []float32, t float64) []float32 {
	if len(a) != len(b) || len(a) == 0 {
		return append([]float32(nil), a...)
	}
	if t <= 0 {
		return append([]float32(nil), a...)
	}
	if t >= 1 {
		return append([]float32(nil), b...)
	}

	onsetA := estimateOnsetIndex(a)
	onsetB := estimateOnsetIndex(b)
	shiftA := t * (onsetB - onsetA)
	shiftB := -(1.0 - t) * (onsetB - onsetA)

	out := make([]float32, len(a))
	wA := 1.0 - t
	wB := t
	for i := range out {
		sA := sampleLinear(a, float64(i)-shiftA)
		sB := sampleLinear(b, float64(i)-shiftB)
		out[i] = float32(wA*sA + wB*sB)
	}
	return out
}

func estimateOnsetIndex(ir []float32) float64 {
	if len(ir) == 0 {
		return 0
	}
	peakIdx := 0
	peakAbs := float32(0)
	for i, v := range ir {
		if a := float32(math.Abs(float64(v))); a > peakAbs {
			peakAbs = a
			peakIdx = i
		}
	}
	if peakAbs == 0 {
		return 0
	}
	lo := max(0, peakIdx-1)
	hi := min(len(ir)-1, peakIdx+1)
	var weightedSum, weightTotal float64
	for i := lo; i <= hi; i++ {
		e := float64(ir[i]) * float64(ir[i])
		weightedSum += float64(i) * e
		weightTotal += e
	}
	if weightTotal <= 0 {
		return float64(peakIdx)
	}
	return weightedSum / weightTotal
}

func sampleLinear(ir []float32, pos float64) float64 {
	if pos < 0 || pos >= float64(len(ir)-1) {
		if pos >= -1 && pos < 0 {
			return float64(ir[0]) * (1.0 + pos)
		}
		if pos >= float64(len(ir)-1) && pos < float64(len(ir)) {
			frac := pos - float64(len(ir)-1)
			return float64(ir[len(ir)-1]) * (1.0 - frac)
		}
		return 0
	}
	idx := int(pos)
	frac := pos - float64(idx)
	return float64(ir[idx])*(1.0-frac) + float64(ir[idx+1])*frac
}
