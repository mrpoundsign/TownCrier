package audio

import "math"

// fftRadix2 performs an in-place Cooley-Tukey radix-2 complex FFT (or IFFT when inverse is true).
// len(buf) must be a power of 2.
func fftRadix2(buf []complex64, inverse bool) {
	n := len(buf)
	if n <= 1 {
		return
	}

	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			buf[i], buf[j] = buf[j], buf[i]
		}
	}

	sign := -2.0 * math.Pi
	if inverse {
		sign = 2.0 * math.Pi
	}

	for size := 2; size <= n; size <<= 1 {
		half := size >> 1
		ang := sign / float64(size)
		wStep := complex64(complex(float32(math.Cos(ang)), float32(math.Sin(ang))))
		for start := 0; start < n; start += size {
			w := complex64(1)
			for k := range half {
				u := buf[start+k]
				v := buf[start+k+half] * w
				buf[start+k] = u + v
				buf[start+k+half] = u - v
				w *= wStep
			}
		}
	}

	if inverse {
		invN := float32(1.0 / float64(n))
		for i := range buf {
			buf[i] = complex(real(buf[i])*invN, imag(buf[i])*invN)
		}
	}
}
