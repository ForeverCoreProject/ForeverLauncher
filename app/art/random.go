// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package main

// rng is the Mersenne Twister (MT19937) seeded and drawn from exactly as the art was first drawn with: an integer
// seed goes through init_by_array as its 32-bit words, a float is two draws giving 53 bits, and a choice among n is
// rejection sampling over the fewest bits that hold n. So a seed here gives the same numbers, and the same art, as it
// always has. The seeds are small, so the key is one word.
type rng struct {
	mt  [624]uint32
	mti int
}

func newRNG(seed uint32) *rng {
	r := &rng{}
	r.initGenrand(19650218)
	key := []uint32{seed}
	i, j := 1, 0
	for k := max(len(r.mt), len(key)); k > 0; k-- {
		r.mt[i] = (r.mt[i] ^ ((r.mt[i-1] ^ (r.mt[i-1] >> 30)) * 1664525)) + key[j] + uint32(j)
		i++
		j++
		if i >= len(r.mt) {
			r.mt[0] = r.mt[len(r.mt)-1]
			i = 1
		}
		if j >= len(key) {
			j = 0
		}
	}
	for k := len(r.mt) - 1; k > 0; k-- {
		r.mt[i] = (r.mt[i] ^ ((r.mt[i-1] ^ (r.mt[i-1] >> 30)) * 1566083941)) - uint32(i)
		i++
		if i >= len(r.mt) {
			r.mt[0] = r.mt[len(r.mt)-1]
			i = 1
		}
	}
	r.mt[0] = 0x80000000
	return r
}

func (r *rng) initGenrand(s uint32) {
	r.mt[0] = s
	for i := 1; i < len(r.mt); i++ {
		r.mt[i] = 1812433253*(r.mt[i-1]^(r.mt[i-1]>>30)) + uint32(i)
	}
	r.mti = len(r.mt)
}

func (r *rng) uint32() uint32 {
	const n, m = 624, 397
	if r.mti >= n {
		mag := [2]uint32{0, 0x9908b0df}
		var kk int
		for kk = 0; kk < n-m; kk++ {
			y := (r.mt[kk] & 0x80000000) | (r.mt[kk+1] & 0x7fffffff)
			r.mt[kk] = r.mt[kk+m] ^ (y >> 1) ^ mag[y&1]
		}
		for ; kk < n-1; kk++ {
			y := (r.mt[kk] & 0x80000000) | (r.mt[kk+1] & 0x7fffffff)
			r.mt[kk] = r.mt[kk+(m-n)] ^ (y >> 1) ^ mag[y&1]
		}
		y := (r.mt[n-1] & 0x80000000) | (r.mt[0] & 0x7fffffff)
		r.mt[n-1] = r.mt[m-1] ^ (y >> 1) ^ mag[y&1]
		r.mti = 0
	}
	y := r.mt[r.mti]
	r.mti++
	y ^= y >> 11
	y ^= (y << 7) & 0x9d2c5680
	y ^= (y << 15) & 0xefc60000
	y ^= y >> 18
	return y
}

// random is a float in [0, 1) with 53 random bits.
func (r *rng) random() float64 {
	a, b := r.uint32()>>5, r.uint32()>>6
	return (float64(a)*67108864.0 + float64(b)) * (1.0 / 9007199254740992.0)
}

// uniform is a + (b-a)·random(). The conversion keeps the product rounded on its own, never fused into the sum.
func (r *rng) uniform(a, b float64) float64 {
	return a + float64((b-a)*r.random())
}

// choice picks one of xs: the fewest bits that hold len(xs), drawn again while too big.
func (r *rng) choice(xs []float64) float64 {
	n := uint32(len(xs))
	k := 0
	for v := n; v > 0; v >>= 1 {
		k++
	}
	for {
		v := r.uint32() >> (32 - k)
		if v < n {
			return xs[v]
		}
	}
}
