//go:build ignore

// Command gen builds the embedded full-360° 24 kHz diffuse-field-equalized (DFE)
// MIT KEMAR HRIR table (kemar_24k.bin) from MIT Media Lab's compact.zip dataset.
//
// Usage:
//
//	go run pkg/audio/hrtf/gen/main.go
//	go run pkg/audio/hrtf/gen/main.go -zip path/to/compact.zip -out pkg/audio/hrtf/kemar_24k.bin
package main

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"math"
	"math/cmplx"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	defaultKEMARZipURL = "https://sound.media.mit.edu/resources/KEMAR/compact.zip"
	srcSampleRate      = 44100
	dstSampleRate      = 24000
	dstTaps            = 72
	dfeFFTSize         = 256
	dfeFilterLen       = 64
	kaiserBeta         = 6.5
	kaiserHalfWings    = 16
	cutoffFraction     = 0.46 // relative to dstSampleRate (0.46 * 24kHz ~= 11.04kHz)
)

var targetElevations = []int{-30, -20, -10, 0, 10, 20, 30, 40}

type hrirEntry struct {
	azimuth int
	left    []float64
	right   []float64
}

func main() {
	zipPath := flag.String("zip", "", "Optional path to local MIT KEMAR compact.zip")
	outPath := flag.String("out", filepath.Join("pkg", "audio", "hrtf", "kemar_24k.bin"), "Output binary path")
	flag.Parse()

	rawZip, err := loadZipBytes(*zipPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load compact.zip: %v\n", err)
		os.Exit(1)
	}

	zr, err := zip.NewReader(bytes.NewReader(rawZip), int64(len(rawZip)))
	if err != nil {
		fmt.Fprintf(os.Stderr, "open zip: %v\n", err)
		os.Exit(1)
	}

	targetElevSet := make(map[int]bool, len(targetElevations))
	for _, el := range targetElevations {
		targetElevSet[el] = true
	}

	byElev := make(map[int][]hrirEntry)
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !strings.HasSuffix(strings.ToLower(f.Name), ".wav") {
			continue
		}
		el, az, ok := parseKEMARFilename(filepath.Base(f.Name))
		if !ok || !targetElevSet[el] || az < 0 || az > 180 {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			fmt.Fprintf(os.Stderr, "open %s: %v\n", f.Name, err)
			os.Exit(1)
		}
		wavBytes, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			fmt.Fprintf(os.Stderr, "read %s: %v\n", f.Name, err)
			os.Exit(1)
		}
		left44, right44, sr, err := parseStereoWAV16(wavBytes)
		if err != nil {
			fmt.Fprintf(os.Stderr, "parse %s: %v\n", f.Name, err)
			os.Exit(1)
		}
		if sr != srcSampleRate {
			fmt.Fprintf(os.Stderr, "%s: unexpected sample rate %d (want %d)\n", f.Name, sr, srcSampleRate)
			os.Exit(1)
		}

		left24 := resampleIRKaiser(left44, srcSampleRate, dstSampleRate, dstTaps)
		right24 := resampleIRKaiser(right44, srcSampleRate, dstSampleRate, dstTaps)

		byElev[el] = append(byElev[el], hrirEntry{
			azimuth: az,
			left:    left24,
			right:   right24,
		})
	}

	for _, el := range targetElevations {
		entries := byElev[el]
		if len(entries) == 0 {
			fmt.Fprintf(os.Stderr, "missing elevation %d in compact.zip\n", el)
			os.Exit(1)
		}
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].azimuth < entries[j].azimuth
		})
		byElev[el] = entries
	}

	// Build minimum-phase Diffuse-Field Equalization (DFE) inverse filter so headphone playback
	// does not double-boost KEMAR's +11 dB ear-canal/pinna resonance around 2–3.5 kHz.
	dfeFilter := buildMinimumPhaseDFEFilter(byElev, targetElevations)

	for _, el := range targetElevations {
		entries := byElev[el]
		for i := range entries {
			entries[i].left = taperTail(convolveCausalTruncate(entries[i].left, dfeFilter, dstTaps), 8)
			entries[i].right = taperTail(convolveCausalTruncate(entries[i].right, dfeFilter, dstTaps), 8)
		}
		byElev[el] = entries
	}

	// Normalize globally so the diffuse-field average speech-band (300..3000 Hz) RMS equals 1.0.
	speechRMS := diffuseSpeechBandRMS(byElev, targetElevations, dstSampleRate, 300, 3000)
	if speechRMS <= 0 {
		fmt.Fprintf(os.Stderr, "invalid speech-band RMS %v\n", speechRMS)
		os.Exit(1)
	}
	normFactor := 1.0 / speechRMS

	maxAbs := 0.0
	for _, el := range targetElevations {
		entries := byElev[el]
		for i := range entries {
			for k := range entries[i].left {
				entries[i].left[k] *= normFactor
				entries[i].right[k] *= normFactor
				if a := math.Abs(entries[i].left[k]); a > maxAbs {
					maxAbs = a
				}
				if a := math.Abs(entries[i].right[k]); a > maxAbs {
					maxAbs = a
				}
			}
		}
	}
	if maxAbs <= 0 {
		fmt.Fprintf(os.Stderr, "zero peak magnitude across HRIRs\n")
		os.Exit(1)
	}

	scale := float32(maxAbs / 32767.0)
	invScale := 1.0 / float64(scale)

	var out bytes.Buffer
	out.WriteString("TCKH")
	_ = binary.Write(&out, binary.LittleEndian, uint16(1))
	_ = binary.Write(&out, binary.LittleEndian, uint32(dstSampleRate))
	_ = binary.Write(&out, binary.LittleEndian, uint16(dstTaps))
	_ = binary.Write(&out, binary.LittleEndian, scale)
	_ = binary.Write(&out, binary.LittleEndian, uint16(len(targetElevations)))

	totalEntries := 0
	for _, el := range targetElevations {
		entries := byElev[el]
		_ = binary.Write(&out, binary.LittleEndian, int16(el))
		_ = binary.Write(&out, binary.LittleEndian, uint16(len(entries)))
		for _, e := range entries {
			_ = binary.Write(&out, binary.LittleEndian, int16(e.azimuth))
			for _, v := range e.left {
				q := math.Round(v * invScale)
				if q > 32767 {
					q = 32767
				} else if q < -32768 {
					q = -32768
				}
				_ = binary.Write(&out, binary.LittleEndian, int16(q))
			}
			for _, v := range e.right {
				q := math.Round(v * invScale)
				if q > 32767 {
					q = 32767
				} else if q < -32768 {
					q = -32768
				}
				_ = binary.Write(&out, binary.LittleEndian, int16(q))
			}
			totalEntries++
		}
	}

	if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir output dir: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*outPath, out.Bytes(), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "write output %s: %v\n", *outPath, err)
		os.Exit(1)
	}

	fmt.Printf("Wrote %s (%d bytes, %d elevations, %d azimuth entries, %d taps @ %d Hz, scale=%g)\n",
		*outPath, out.Len(), len(targetElevations), totalEntries, dstTaps, dstSampleRate, scale)
}

func buildMinimumPhaseDFEFilter(byElev map[int][]hrirEntry, elevations []int) []float64 {
	power := make([]float64, dfeFFTSize)
	totalWeight := 0.0

	for _, el := range elevations {
		entries := byElev[el]
		cosEl := math.Max(0.1, math.Cos(float64(el)*math.Pi/180.0))
		ringWeightSum := 0.0
		for _, e := range entries {
			if e.azimuth == 0 || e.azimuth == 180 {
				ringWeightSum += 1.0
			} else {
				ringWeightSum += 2.0
			}
		}
		for _, e := range entries {
			azMult := 2.0
			if e.azimuth == 0 || e.azimuth == 180 {
				azMult = 1.0
			}
			w := cosEl * azMult / ringWeightSum
			totalWeight += w

			specL := fftReal(e.left, dfeFFTSize)
			specR := fftReal(e.right, dfeFFTSize)
			for k := range dfeFFTSize {
				pL := real(specL[k])*real(specL[k]) + imag(specL[k])*imag(specL[k])
				pR := real(specR[k])*real(specR[k]) + imag(specR[k])*imag(specR[k])
				power[k] += w * 0.5 * (pL + pR)
			}
		}
	}

	var meanPower float64
	for k := range dfeFFTSize {
		power[k] /= totalWeight
		meanPower += power[k]
	}
	meanPower /= float64(dfeFFTSize)
	reg := 0.015 * meanPower

	invMag := make([]float64, dfeFFTSize)
	bin10k := int(math.Round(10000.0 * float64(dfeFFTSize) / float64(dstSampleRate)))
	ref10k := 1.0 / math.Sqrt(power[bin10k]+reg)

	for k := range dfeFFTSize {
		bin := k
		if bin > dfeFFTSize/2 {
			bin = dfeFFTSize - bin
		}
		freq := float64(bin) * float64(dstSampleRate) / float64(dfeFFTSize)
		m := 1.0 / math.Sqrt(power[k]+reg)
		if freq > 10000.0 {
			t := math.Min(1.0, (freq-10000.0)/2000.0)
			taper := 0.5 * (1.0 + math.Cos(math.Pi*t))
			m = m*taper + ref10k*(1.0-taper)
		}
		invMag[k] = m
	}

	logSpec := make([]complex128, dfeFFTSize)
	for k := range dfeFFTSize {
		logSpec[k] = complex(math.Log(math.Max(1e-8, invMag[k])), 0)
	}
	ceps := fftComplex(logSpec, true)
	ceps[0] = complex(real(ceps[0]), 0)
	for n := 1; n < dfeFFTSize/2; n++ {
		ceps[n] *= 2.0
	}
	ceps[dfeFFTSize/2] = complex(real(ceps[dfeFFTSize/2]), 0)
	for n := dfeFFTSize/2 + 1; n < dfeFFTSize; n++ {
		ceps[n] = 0
	}

	minPhaseLogSpec := fftComplex(ceps, false)
	minPhaseSpec := make([]complex128, dfeFFTSize)
	for k := range dfeFFTSize {
		minPhaseSpec[k] = cmplx.Exp(minPhaseLogSpec[k])
	}
	irComplex := fftComplex(minPhaseSpec, true)
	out := make([]float64, dfeFilterLen)
	for i := range out {
		out[i] = real(irComplex[i])
	}
	return taperTail(out, 8)
}

func convolveCausalTruncate(a, b []float64, outLen int) []float64 {
	out := make([]float64, outLen)
	for n := range outLen {
		var sum float64
		for m := 0; m < len(b) && m <= n; m++ {
			k := n - m
			if k < len(a) {
				sum += a[k] * b[m]
			}
		}
		out[n] = sum
	}
	return out
}

func taperTail(ir []float64, fadeLen int) []float64 {
	if fadeLen <= 0 || len(ir) < fadeLen {
		return ir
	}
	start := len(ir) - fadeLen
	for i := range fadeLen {
		w := 0.5 * (1.0 + math.Cos(math.Pi*float64(i+1)/float64(fadeLen)))
		ir[start+i] *= w
	}
	return ir
}

func fftReal(x []float64, n int) []complex128 {
	buf := make([]complex128, n)
	for i := 0; i < len(x) && i < n; i++ {
		buf[i] = complex(x[i], 0)
	}
	return fftComplex(buf, false)
}

func fftComplex(in []complex128, inverse bool) []complex128 {
	n := len(in)
	a := make([]complex128, n)
	copy(a, in)

	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			a[i], a[j] = a[j], a[i]
		}
	}

	sign := -2.0 * math.Pi
	if inverse {
		sign = 2.0 * math.Pi
	}
	for size := 2; size <= n; size <<= 1 {
		half := size >> 1
		ang := sign / float64(size)
		wStep := complex(math.Cos(ang), math.Sin(ang))
		for start := 0; start < n; start += size {
			w := complex(1, 0)
			for k := range half {
				u := a[start+k]
				v := a[start+k+half] * w
				a[start+k] = u + v
				a[start+k+half] = u - v
				w *= wStep
			}
		}
	}

	if inverse {
		invN := complex(1.0/float64(n), 0)
		for i := range a {
			a[i] *= invN
		}
	}
	return a
}

func loadZipBytes(localPath string) ([]byte, error) {
	if strings.TrimSpace(localPath) != "" {
		return os.ReadFile(localPath)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(defaultKEMARZipURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, defaultKEMARZipURL)
	}
	return io.ReadAll(resp.Body)
}

func parseKEMARFilename(base string) (elev, az int, ok bool) {
	lower := strings.ToLower(base)
	if !strings.HasPrefix(lower, "h") || !strings.HasSuffix(lower, "a.wav") {
		return 0, 0, false
	}
	core := strings.TrimSuffix(strings.TrimPrefix(lower, "h"), "a.wav")
	eIdx := strings.IndexByte(core, 'e')
	if eIdx <= 0 || eIdx >= len(core)-1 {
		return 0, 0, false
	}
	elVal, err1 := strconv.Atoi(core[:eIdx])
	azVal, err2 := strconv.Atoi(core[eIdx+1:])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return elVal, azVal, true
}

func parseStereoWAV16(data []byte) (left, right []float64, sampleRate int, err error) {
	if len(data) < 44 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, nil, 0, fmt.Errorf("not a RIFF/WAVE file")
	}
	pos := 12
	var channels uint16
	var bitsPerSample uint16
	var sr uint32
	var pcmData []byte
	for pos+8 <= len(data) {
		chunkID := string(data[pos : pos+4])
		chunkSize := int(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		pos += 8
		if chunkSize < 0 || pos+chunkSize > len(data) {
			return nil, nil, 0, fmt.Errorf("truncated chunk %q", chunkID)
		}
		switch chunkID {
		case "fmt ":
			if chunkSize < 16 {
				return nil, nil, 0, fmt.Errorf("short fmt chunk")
			}
			audioFmt := binary.LittleEndian.Uint16(data[pos : pos+2])
			if audioFmt != 1 {
				return nil, nil, 0, fmt.Errorf("unsupported audio format %d", audioFmt)
			}
			channels = binary.LittleEndian.Uint16(data[pos+2 : pos+4])
			sr = binary.LittleEndian.Uint32(data[pos+4 : pos+8])
			bitsPerSample = binary.LittleEndian.Uint16(data[pos+14 : pos+16])
		case "data":
			pcmData = data[pos : pos+chunkSize]
		}
		pos += chunkSize
		if chunkSize%2 == 1 && pos < len(data) {
			pos++
		}
	}
	if channels != 2 || bitsPerSample != 16 || len(pcmData) == 0 {
		return nil, nil, 0, fmt.Errorf("expected 16-bit stereo PCM (got ch=%d bps=%d data=%d)", channels, bitsPerSample, len(pcmData))
	}
	frames := len(pcmData) / 4
	left = make([]float64, frames)
	right = make([]float64, frames)
	for i := range frames {
		l := int16(binary.LittleEndian.Uint16(pcmData[i*4 : i*4+2]))
		r := int16(binary.LittleEndian.Uint16(pcmData[i*4+2 : i*4+4]))
		left[i] = float64(l) / 32768.0
		right[i] = float64(r) / 32768.0
	}
	return left, right, int(sr), nil
}

func resampleIRKaiser(src []float64, srcRate, dstRate, outLen int) []float64 {
	out := make([]float64, outLen)
	ratio := float64(srcRate) / float64(dstRate)
	fc := cutoffFraction / ratio
	gainComp := (2.0 * fc) * ratio
	halfWidth := float64(kaiserHalfWings) * ratio
	i0Beta := besselI0(kaiserBeta)

	for n := range outLen {
		center := float64(n) * ratio
		start := int(math.Floor(center - halfWidth))
		end := int(math.Ceil(center + halfWidth))
		if start < 0 {
			start = 0
		}
		if end >= len(src) {
			end = len(src) - 1
		}
		var sum float64
		for k := start; k <= end; k++ {
			dx := float64(k) - center
			u := dx / halfWidth
			if math.Abs(u) >= 1.0 {
				continue
			}
			w := besselI0(kaiserBeta*math.Sqrt(1.0-u*u)) / i0Beta
			var sinc float64
			arg := 2.0 * fc * dx
			if math.Abs(arg) < 1e-12 {
				sinc = 1.0
			} else {
				sinc = math.Sin(math.Pi*arg) / (math.Pi * arg)
			}
			sum += src[k] * sinc * w * gainComp
		}
		out[n] = sum
	}
	return out
}

func besselI0(x float64) float64 {
	sum := 1.0
	term := 1.0
	y := (x * x) / 4.0
	for k := 1; k <= 32; k++ {
		term *= y / float64(k*k)
		sum += term
		if term < 1e-15*sum {
			break
		}
	}
	return sum
}

func diffuseSpeechBandRMS(byElev map[int][]hrirEntry, elevations []int, sampleRate int, fLo, fHi float64) float64 {
	const steps = 48
	var totalPower, totalWeight float64
	for _, el := range elevations {
		entries := byElev[el]
		cosEl := math.Max(0.1, math.Cos(float64(el)*math.Pi/180.0))
		ringWeightSum := 0.0
		for _, e := range entries {
			if e.azimuth == 0 || e.azimuth == 180 {
				ringWeightSum += 1.0
			} else {
				ringWeightSum += 2.0
			}
		}
		for _, e := range entries {
			azMult := 2.0
			if e.azimuth == 0 || e.azimuth == 180 {
				azMult = 1.0
			}
			w := cosEl * azMult / ringWeightSum
			totalWeight += w

			var entryPower float64
			for i := range steps {
				freq := fLo + (fHi-fLo)*float64(i)/float64(steps-1)
				omega := 2.0 * math.Pi * freq / float64(sampleRate)
				magL := dftMagAtOmega(e.left, omega)
				magR := dftMagAtOmega(e.right, omega)
				entryPower += 0.5 * (magL*magL + magR*magR)
			}
			totalPower += w * (entryPower / float64(steps))
		}
	}
	return math.Sqrt(totalPower / totalWeight)
}

func dftMagAtOmega(ir []float64, omega float64) float64 {
	var re, im float64
	for n, h := range ir {
		angle := omega * float64(n)
		re += h * math.Cos(angle)
		im -= h * math.Sin(angle)
	}
	return math.Hypot(re, im)
}
