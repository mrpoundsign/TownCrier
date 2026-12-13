package audio

import (
	"fmt"
	"math"

	"github.com/mrpoundsign/TownCrier/pkg/audio/hrtf"
)

const (
	defaultSpatialDistanceM float32 = 2.5
	minSpatialDistanceM     float32 = 0.8
	maxSpatialDistanceM     float32 = 8.0
	speedOfSoundMPS         float64 = 343.0
	maxReflectionTailSec    float64 = 0.38

	// MinSpatialSampleRate is the minimum accepted sample rate for spatial processing.
	MinSpatialSampleRate = 8000
	// MaxSpatialSampleRate is the maximum accepted sample rate for spatial processing.
	MaxSpatialSampleRate = 96000
	// MaxResampleSpatialSampleRate is the upper bound above which spatial PCM is rejected rather than resampled.
	MaxResampleSpatialSampleRate = 384000
)

// NormalizeSpatialSampleRate bounds spatial sample rates to prevent excessive buffer allocation,
// falling back to the embedded HRIR table sample rate (24 kHz) when out of range.
func NormalizeSpatialSampleRate(sampleRate int) int {
	if sampleRate < MinSpatialSampleRate || sampleRate > MaxSpatialSampleRate {
		return hrtf.SampleRate()
	}
	return sampleRate
}

// PrepareSpatialPCM normalizes mono PCM sample rates for spatial processing without distorting
// playback pitch: unspecified rates (<= 0) default to the embedded 24 kHz HRIR rate, rates in
// [MinSpatialSampleRate, MaxSpatialSampleRate] pass through untouched, valid high-res rates up to
// MaxResampleSpatialSampleRate are downsampled to 24 kHz, and absurd rates return an error.
func PrepareSpatialPCM(samples []float32, sampleRate int) ([]float32, int, error) {
	if sampleRate <= 0 {
		return samples, hrtf.SampleRate(), nil
	}
	if sampleRate >= MinSpatialSampleRate && sampleRate <= MaxSpatialSampleRate {
		return samples, sampleRate, nil
	}
	if sampleRate > MaxSpatialSampleRate && sampleRate <= MaxResampleSpatialSampleRate {
		target := hrtf.SampleRate()
		if len(samples) == 0 {
			return samples, target, nil
		}
		if outLen := int(float64(len(samples)) / (float64(sampleRate) / float64(target))); outLen <= 0 {
			return nil, 0, fmt.Errorf("spatial PCM buffer too short (%d samples at %d Hz) to downsample to %d Hz", len(samples), sampleRate, target)
		}
		return ResamplePCM(samples, sampleRate, target), target, nil
	}
	return nil, 0, fmt.Errorf("unsupported spatial sample rate %d Hz (supported: %d..%d Hz)", sampleRate, MinSpatialSampleRate, MaxResampleSpatialSampleRate)
}

// SpatialPosition describes a virtual sound source position in front of the listener.
type SpatialPosition struct {
	AzimuthDeg   float32 // -180..+180 (negative = left, 0 = center, positive = right)
	ElevationDeg float32 // -30 (below) .. 0 (ear level) .. +40 (above)
	DistanceM    float32 // Meters from listener (<= 0 defaults to 2.0m; clamped to [0.8, 6.0])
}

// SpatialOptions configures binaural 3D spatialization for mono audio.
type SpatialOptions struct {
	Position     SpatialPosition
	RoomAmbience float32 // 0.0 (dry DFE HRTF) .. 1.0 (full shoebox BRIR + diffuse FDN room tail)
	Gain         float32 // Output multiplier (<= 0 defaults to 1.0; clamped to [0.0, 2.0])
}

type fdnDelayLine struct {
	buf      []float32
	idx      int
	feedback float32
	lpState  float32
}

// SpatialProcessor applies stateful partitioned-FFT Binaural Room Impulse Response (BRIR)
// convolution using diffuse-field-equalized MIT KEMAR HRIRs (direct path + 1st & 2nd order
// 3D room reflections) paired with a pre-delayed 4-line Hadamard FDN diffuse stereo tail.
type SpatialProcessor struct {
	sampleRate    int
	gain          float32
	roomAmbience  float32
	hrirTaps      int
	brirLen       int
	partSize      int
	fftSize       int
	numParts      int
	maxFlushCount int

	partL      [][]complex64
	partR      [][]complex64
	inHistory  [][]complex64
	histHead   int
	fftIn      []complex64
	accL       []complex64
	accR       []complex64
	overlapL   []float32
	overlapR   []float32
	inAccum    []float32

	preDelayRing []float32
	preDelayIdx  int
	fdnLPInAlpha float32
	fdnLPInState float32
	fdnLPAlpha   float32
	fdnLines     [4]fdnDelayLine
	fdnGain      float32
	hasFDN       bool
}

// NewSpatialProcessor constructs a stateful binaural room spatializer for the given sample rate and options.
func NewSpatialProcessor(sampleRate int, opts SpatialOptions) *SpatialProcessor {
	sampleRate = NormalizeSpatialSampleRate(sampleRate)

	az := clampFloat32(opts.Position.AzimuthDeg, -180.0, 180.0)
	el := clampFloat32(opts.Position.ElevationDeg, -30.0, 40.0)
	dist := opts.Position.DistanceM
	if dist <= 0 {
		dist = defaultSpatialDistanceM
	} else {
		dist = clampFloat32(dist, minSpatialDistanceM, maxSpatialDistanceM)
	}

	gain := opts.Gain
	if gain <= 0 {
		gain = 1.0
	} else if gain > 2.0 {
		gain = 2.0
	}

	roomAmbience := clampFloat32(opts.RoomAmbience, 0.0, 1.0)

	partSize := 256
	if sampleRate > 32000 {
		partSize = 512
	}
	fftSize := partSize * 2

	numParts := 1
	if roomAmbience > 0 {
		numParts = 4 // ~42.7 ms at 24 kHz for 6 first-order early reflections
	}
	brirLen := numParts * partSize

	maxFlushCap := max(1, int(math.Round(maxReflectionTailSec*float64(sampleRate))))
	p := &SpatialProcessor{
		sampleRate:    sampleRate,
		gain:          gain,
		roomAmbience:  roomAmbience,
		partSize:      partSize,
		fftSize:       fftSize,
		numParts:      numParts,
		brirLen:       brirLen,
		maxFlushCount: maxFlushCap,
		fftIn:         make([]complex64, fftSize),
		accL:          make([]complex64, fftSize),
		accR:          make([]complex64, fftSize),
		overlapL:      make([]float32, partSize),
		overlapR:      make([]float32, partSize),
		inAccum:       make([]float32, 0, partSize*2),
	}

	p.initBRIRPartitions(az, el, dist, sampleRate, roomAmbience)
	if roomAmbience > 0 {
		p.initFDN(sampleRate, roomAmbience)
	}

	return p
}

func (p *SpatialProcessor) getResampledHRIR(azDeg, elDeg float32) (left, right []float32) {
	lIR, rIR := hrtf.Interpolate(azDeg, elDeg)
	hrtfRate := hrtf.SampleRate()
	if p.sampleRate != hrtfRate {
		lIR = resampleHRTFTaps(lIR, hrtfRate, p.sampleRate)
		rIR = resampleHRTFTaps(rIR, hrtfRate, p.sampleRate)
	}
	return lIR, rIR
}

func (p *SpatialProcessor) initBRIRPartitions(azDeg, elDeg, distM float32, sampleRate int, ambience float32) {
	brirL := make([]float32, p.brirLen)
	brirR := make([]float32, p.brirLen)

	// 1. Direct path HRIR with clean distance attenuation, low-end distance thinning, and air absorption.
	directL, directR := p.getResampledHRIR(azDeg, elDeg)
	p.hrirTaps = len(directL)
	directGain := clampFloat32(float32(math.Pow(1.4/float64(distM), 0.55)), 0.36, 1.08)
	if distM > 1.2 {
		hpDepth := float32(clampFloat64((float64(distM)-1.2)/(6.0-1.2), 0.0, 1.0))
		fcLow := math.Min(240.0, 0.40*float64(sampleRate))
		lowAlpha := float32(1.0 - math.Exp(-2.0*math.Pi*fcLow/float64(sampleRate)))
		applyDistanceLowThinning(directL, lowAlpha, hpDepth)
		applyDistanceLowThinning(directR, lowAlpha, hpDepth)

		tAir := clampFloat64((float64(distM)-1.2)/(6.5-1.2), 0.0, 1.0)
		fcAir := clampFloat64(11000.0-7400.0*tAir, 3400.0, 0.46*float64(sampleRate))
		airAlpha := float32(1.0 - math.Exp(-2.0*math.Pi*fcAir/float64(sampleRate)))
		applyOnePoleLPInPlace(directL, airAlpha)
		applyOnePoleLPInPlace(directR, airAlpha)
	}
	for k := 0; k < len(directL) && k < p.brirLen; k++ {
		brirL[k] += directL[k] * directGain
		brirR[k] += directR[k] * directGain
	}

	// 2. Fixed, subtle 6-wall first-order early reflections (cleanly below direct voice, never muddy).
	if ambience > 0 {
		const (
			listenerZ = 1.25
			roomMinX  = -4.0
			roomMaxX  = 4.0
			roomMinY  = -2.8
			roomMaxY  = 9.0
			roomMinZ  = 0.0
			roomMaxZ  = 3.6
		)

		azRad := float64(azDeg) * math.Pi / 180.0
		elRad := float64(elDeg) * math.Pi / 180.0
		d := float64(distM)
		sx := clampFloat64(d*math.Sin(azRad)*math.Cos(elRad), roomMinX+0.25, roomMaxX-0.25)
		sy := clampFloat64(d*math.Cos(azRad)*math.Cos(elRad), 0.25, roomMaxY-0.25)
		sz := clampFloat64(listenerZ+d*math.Sin(elRad), roomMinZ+0.25, roomMaxZ-0.25)

		type imageSource struct {
			x, y, z   float64
			wallCoeff float64
		}
		images := []imageSource{
			{x: 2*roomMinX - sx, y: sy, z: sz, wallCoeff: 0.42}, // Left wall
			{x: 2*roomMaxX - sx, y: sy, z: sz, wallCoeff: 0.42}, // Right wall
			{x: sx, y: 2*roomMaxY - sy, z: sz, wallCoeff: 0.42}, // Front wall
			{x: sx, y: 2*roomMinY - sy, z: sz, wallCoeff: 0.42}, // Back wall
			{x: sx, y: sy, z: 2*roomMinZ - sz, wallCoeff: 0.30}, // Floor
			{x: sx, y: sy, z: 2*roomMaxZ - sz, wallCoeff: 0.30}, // Ceiling
		}

		minDelay := max(1, int(math.Round(0.006*float64(sampleRate))))
		wallFC := math.Min(4200.0, 0.44*float64(sampleRate))
		wallAlpha := float32(1.0 - math.Exp(-2.0*math.Pi*wallFC/float64(sampleRate)))

		for _, img := range images {
			dx := img.x
			dy := img.y
			dz := img.z - listenerZ
			dRefl := math.Sqrt(dx*dx + dy*dy + dz*dz)
			if dRefl <= d {
				continue
			}
			delay := max(int(math.Round((dRefl-d)/speedOfSoundMPS*float64(sampleRate))), minDelay)
			if delay >= p.brirLen {
				continue
			}

			reflAz := float32(math.Atan2(dx, dy) * 180.0 / math.Pi)
			reflEl := float32(math.Atan2(dz, math.Hypot(dx, dy)) * 180.0 / math.Pi)
			rL, rR := p.getResampledHRIR(reflAz, reflEl)
			applyOnePoleLPInPlace(rL, wallAlpha)
			applyOnePoleLPInPlace(rR, wallAlpha)

			reflGain := float32(math.Min(0.28, float64(ambience)*img.wallCoeff*(2.2/dRefl)))
			maxK := min(len(rL), p.brirLen-delay)
			for k := range maxK {
				brirL[delay+k] += rL[k] * reflGain
				brirR[delay+k] += rR[k] * reflGain
			}
		}
	}

	// 3. Transform BRIR partitions to frequency domain.
	p.partL = make([][]complex64, p.numParts)
	p.partR = make([][]complex64, p.numParts)
	p.inHistory = make([][]complex64, p.numParts)
	for idx := range p.numParts {
		hl := make([]complex64, p.fftSize)
		hr := make([]complex64, p.fftSize)
		off := idx * p.partSize
		for k := range p.partSize {
			hl[k] = complex(brirL[off+k], 0)
			hr[k] = complex(brirR[off+k], 0)
		}
		fftRadix2(hl, false)
		fftRadix2(hr, false)
		p.partL[idx] = hl
		p.partR[idx] = hr
		p.inHistory[idx] = make([]complex64, p.fftSize)
	}
}

func (p *SpatialProcessor) initFDN(sampleRate int, ambience float32) {
	a := float64(ambience)
	preDelaySamples := max(1, int(math.Round(0.022*float64(sampleRate))))
	p.preDelayRing = make([]float32, preDelaySamples)

	fcIn := math.Min(3600.0, 0.42*float64(sampleRate))
	p.fdnLPInAlpha = float32(1.0 - math.Exp(-2.0*math.Pi*fcIn/float64(sampleRate)))

	base24k := [4]int{557, 709, 883, 1091}
	rt60 := 0.16 + 0.24*a // tight, non-boomy room glue (0.22s at 25%, 0.40s max)
	fcFDN := math.Min(2600.0, 0.42*float64(sampleRate))
	p.fdnLPAlpha = float32(1.0 - math.Exp(-2.0*math.Pi*fcFDN/float64(sampleRate)))
	p.fdnGain = float32(0.11 * a)

	for i, base := range base24k {
		length := max(16, int(math.Round(float64(base)*float64(sampleRate)/24000.0)))
		delaySec := float64(length) / float64(sampleRate)
		fb := math.Pow(10.0, -3.0*delaySec/rt60)
		if fb > 0.90 {
			fb = 0.90
		}
		p.fdnLines[i] = fdnDelayLine{
			buf:      make([]float32, length),
			feedback: float32(fb),
		}
	}
	p.hasFDN = true
}

// Process converts a chunk of mono float32 PCM samples into interleaved stereo [L, R, L, R, ...]
// while preserving partitioned-FFT overlap and FDN reverb state across streaming calls.
func (p *SpatialProcessor) Process(mono []float32) []float32 {
	if len(mono) == 0 {
		return nil
	}
	p.inAccum = append(p.inAccum, mono...)
	fullBlocks := len(p.inAccum) / p.partSize
	if fullBlocks == 0 {
		return nil
	}
	out := make([]float32, fullBlocks*p.partSize*2)
	for b := range fullBlocks {
		off := b * p.partSize
		p.processBlock(p.inAccum[off:off+p.partSize], out[off*2:off*2+p.partSize*2])
	}
	rem := len(p.inAccum) - fullBlocks*p.partSize
	if rem > 0 {
		copy(p.inAccum[:rem], p.inAccum[fullBlocks*p.partSize:])
	}
	p.inAccum = p.inAccum[:rem]
	return out
}

// Flush drains any buffered input samples along with the BRIR and subtle FDN room tail
// as interleaved stereo PCM, applying a smooth 32ms cosine fade-out at the end when wet.
func (p *SpatialProcessor) Flush() []float32 {
	tailSamples := max(0, p.hrirTaps-1)
	if p.roomAmbience > 0 {
		wetTail := int(math.Round((0.12 + 0.22*float64(p.roomAmbience)) * float64(p.sampleRate)))
		tailSamples = max(tailSamples, max(p.brirLen, wetTail))
	}
	tailSamples = min(tailSamples, p.maxFlushCount)

	wantFrames := len(p.inAccum) + tailSamples
	if wantFrames <= 0 {
		return nil
	}

	paddedLen := wantFrames
	if rem := paddedLen % p.partSize; rem != 0 {
		paddedLen += p.partSize - rem
	}
	padded := make([]float32, paddedLen)
	copy(padded, p.inAccum)
	p.inAccum = p.inAccum[:0]

	numBlocks := len(padded) / p.partSize
	out := make([]float32, numBlocks*p.partSize*2)
	for b := range numBlocks {
		off := b * p.partSize
		p.processBlock(padded[off:off+p.partSize], out[off*2:off*2+p.partSize*2])
	}
	out = out[:wantFrames*2]

	if p.roomAmbience > 0 && wantFrames > 0 {
		fadeFrames := min(wantFrames, max(1, p.sampleRate*32/1000))
		start := wantFrames - fadeFrames
		for i := range fadeFrames {
			w := float32(0.5 * (1.0 + math.Cos(math.Pi*float64(i+1)/float64(fadeFrames))))
			frame := start + i
			out[frame*2] *= w
			out[frame*2+1] *= w
		}
	}
	return out
}

func (p *SpatialProcessor) processBlock(monoBlock []float32, stereoOut []float32) {
	// 1. FFT of current mono partition block
	for i := range p.partSize {
		p.fftIn[i] = complex(monoBlock[i], 0)
	}
	for i := p.partSize; i < p.fftSize; i++ {
		p.fftIn[i] = 0
	}
	fftRadix2(p.fftIn, false)
	copy(p.inHistory[p.histHead], p.fftIn)

	// 2. Partitioned frequency-domain convolution
	clear(p.accL)
	clear(p.accR)
	for partIdx := range p.numParts {
		histIdx := p.histHead - partIdx
		if histIdx < 0 {
			histIdx += p.numParts
		}
		inSpec := p.inHistory[histIdx]
		hl := p.partL[partIdx]
		hr := p.partR[partIdx]
		for k := range p.fftSize {
			s := inSpec[k]
			p.accL[k] += s * hl[k]
			p.accR[k] += s * hr[k]
		}
	}
	p.histHead++
	if p.histHead >= p.numParts {
		p.histHead = 0
	}

	fftRadix2(p.accL, true)
	fftRadix2(p.accR, true)

	// 3. Overlap-add + pre-delayed 4-line Hadamard FDN diffuse tail + soft limiter
	preLen := len(p.preDelayRing)
	for i := range p.partSize {
		sumL := real(p.accL[i]) + p.overlapL[i]
		sumR := real(p.accR[i]) + p.overlapR[i]
		p.overlapL[i] = real(p.accL[p.partSize+i])
		p.overlapR[i] = real(p.accR[p.partSize+i])

		if p.hasFDN {
			p.fdnLPInState += p.fdnLPInAlpha * (monoBlock[i] - p.fdnLPInState)
			delayed := p.fdnLPInState
			if preLen > 0 {
				delayed = p.preDelayRing[p.preDelayIdx]
				p.preDelayRing[p.preDelayIdx] = p.fdnLPInState
				p.preDelayIdx++
				if p.preDelayIdx >= preLen {
					p.preDelayIdx = 0
				}
			}

			var d [4]float32
			var v [4]float32
			for k := range 4 {
				line := &p.fdnLines[k]
				dk := line.buf[line.idx]
				d[k] = dk
				line.lpState += p.fdnLPAlpha * (dk - line.lpState)
				v[k] = line.lpState * line.feedback
			}

			sumL += 0.5 * (d[0] - d[1] + d[2] - d[3]) * p.fdnGain
			sumR += 0.5 * (d[0] + d[1] - d[2] - d[3]) * p.fdnGain

			h0 := 0.5 * (v[0] + v[1] + v[2] + v[3])
			h1 := 0.5 * (v[0] - v[1] + v[2] - v[3])
			h2 := 0.5 * (v[0] + v[1] - v[2] - v[3])
			h3 := 0.5 * (v[0] - v[1] - v[2] + v[3])

			h := [4]float32{h0, h1, h2, h3}
			signs := [4]float32{1, -1, 1, -1}
			for k := range 4 {
				line := &p.fdnLines[k]
				line.buf[line.idx] = signs[k]*delayed + h[k]
				line.idx++
				if line.idx >= len(line.buf) {
					line.idx = 0
				}
			}
		}

		stereoOut[i*2] = softLimitSample(sumL * p.gain)
		stereoOut[i*2+1] = softLimitSample(sumR * p.gain)
	}
}

// SpatializeMonoToStereo processes a complete mono buffer into interleaved stereo PCM
// including its natural BRIR and diffuse room-reflection tail.
func SpatializeMonoToStereo(mono []float32, sampleRate int, opts SpatialOptions) []float32 {
	if len(mono) == 0 {
		return nil
	}
	proc := NewSpatialProcessor(sampleRate, opts)
	body := proc.Process(mono)
	tail := proc.Flush()
	if len(tail) == 0 {
		return body
	}
	out := make([]float32, 0, len(body)+len(tail))
	out = append(out, body...)
	out = append(out, tail...)
	return out
}

func applyOnePoleLPInPlace(samples []float32, alpha float32) {
	if alpha >= 1.0 || len(samples) == 0 {
		return
	}
	var state float32
	for i, x := range samples {
		state += alpha * (x - state)
		samples[i] = state
	}
}

func applyDistanceLowThinning(samples []float32, alpha, depth float32) {
	if depth <= 0 || len(samples) == 0 {
		return
	}
	var low float32
	scale := 0.45 * depth
	for i, x := range samples {
		low += alpha * (x - low)
		samples[i] = x - scale*low
	}
}

func resampleHRTFTaps(ir []float32, srcRate, dstRate int) []float32 {
	if len(ir) == 0 || srcRate <= 0 || dstRate <= 0 || srcRate == dstRate {
		return ir
	}
	resampled := ResamplePCM(ir, srcRate, dstRate)
	scale := float32(srcRate) / float32(dstRate)
	out := make([]float32, len(resampled))
	for i, v := range resampled {
		out[i] = v * scale
	}
	return out
}

func softLimitSample(x float32) float32 {
	const knee = 0.95
	const headroom = 0.05
	if x > knee {
		return knee + headroom*float32(math.Tanh(float64(x-knee)/headroom))
	}
	if x < -knee {
		return -knee - headroom*float32(math.Tanh(float64(-x-knee)/headroom))
	}
	return x
}

func clampFloat32(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampFloat64(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
