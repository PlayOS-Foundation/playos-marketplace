// SPDX-License-Identifier: AGPL-3.0-only

// Package ed25519stream verifies Ed25519 signatures over a streaming message.
//
// Go's crypto/ed25519 requires the full message in memory; marketplace packages
// can be up to 1 GiB, so this package implements RFC 8032 verification with a
// streaming SHA-512 hash and mirrors playos_cli/ed25519.py exactly.
package ed25519stream

import (
	"crypto/ed25519"
	"crypto/sha512"
	"io"
	"math/big"
)

var (
	fieldP   *big.Int
	groupL   *big.Int
	curveD   *big.Int
	sqrtI    *big.Int
	baseX    *big.Int
	baseY    *big.Int
	basePnt  point
	identity = point{big.NewInt(0), big.NewInt(1), big.NewInt(1), big.NewInt(0)}
)

func init() {
	fieldP = new(big.Int).Lsh(big.NewInt(1), 255)
	fieldP.Sub(fieldP, big.NewInt(19))
	groupL = new(big.Int).Lsh(big.NewInt(1), 252)
	tail, _ := new(big.Int).SetString("27742317777372353535851937790883648493", 10)
	groupL.Add(groupL, tail)
	inv := modInv(big.NewInt(121666))
	dNum := big.NewInt(-121665)
	curveD = modMul(dNum, inv)
	exp := new(big.Int).Sub(fieldP, big.NewInt(1))
	exp.Div(exp, big.NewInt(4))
	sqrtI = new(big.Int).Exp(big.NewInt(2), exp, fieldP)
	baseX, _ = new(big.Int).SetString("15112221349535400772501151409588531511454012693041857206046113283949847762202", 10)
	baseY, _ = new(big.Int).SetString("46316835694926478169428394003475163141307993866256225615783033603165251855960", 10)
	basePnt = point{new(big.Int).Set(baseX), new(big.Int).Set(baseY),
		big.NewInt(1), modMul(baseX, baseY)}
}

type point struct {
	x, y, z, t *big.Int
}

func mod(x *big.Int) *big.Int {
	r := new(big.Int).Mod(x, fieldP)
	return r
}

func modAdd(a, b *big.Int) *big.Int {
	return mod(new(big.Int).Add(a, b))
}

func modSub(a, b *big.Int) *big.Int {
	return mod(new(big.Int).Sub(a, b))
}

func modMul(a, b *big.Int) *big.Int {
	return mod(new(big.Int).Mul(a, b))
}

func modInv(x *big.Int) *big.Int {
	v := new(big.Int).Mod(x, fieldP)
	if v.Sign() == 0 {
		return big.NewInt(0)
	}
	return new(big.Int).ModInverse(v, fieldP)
}

func pointAdd(p1, p2 point) point {
	x1, y1, z1, t1 := p1.x, p1.y, p1.z, p1.t
	x2, y2, z2, t2 := p2.x, p2.y, p2.z, p2.t
	a := modMul(modSub(y1, x1), modSub(y2, x2))
	b := modMul(modAdd(y1, x1), modAdd(y2, x2))
	c := modMul(modMul(big.NewInt(2), modMul(t1, t2)), curveD)
	d := modMul(big.NewInt(2), modMul(z1, z2))
	e := modSub(b, a)
	f := modSub(d, c)
	g := modAdd(d, c)
	h := modAdd(b, a)
	return point{
		x: modMul(e, f),
		y: modMul(g, h),
		z: modMul(f, g),
		t: modMul(e, h),
	}
}

func pointMul(scalar *big.Int, p point) point {
	result := identity
	addend := p
	k := new(big.Int).Set(scalar)
	for k.Sign() > 0 {
		if k.Bit(0) == 1 {
			result = pointAdd(result, addend)
		}
		addend = pointAdd(addend, addend)
		k.Rsh(k, 1)
	}
	return result
}

func pointCompress(p point) []byte {
	zi := modInv(p.z)
	x := modMul(p.x, zi)
	y := modMul(p.y, zi)
	out := make([]byte, 32)
	yb := y.Bytes()
	// little-endian 32-byte encoding (y < p < 2^255)
	for i := 0; i < len(yb) && i < 32; i++ {
		out[i] = yb[len(yb)-1-i]
	}
	if x.Bit(0) == 1 {
		out[31] |= 0x80
	}
	return out
}

func pointDecompress(data []byte) (point, bool) {
	if len(data) != 32 {
		return point{}, false
	}
	yBytes := append([]byte(nil), data...)
	sign := yBytes[31] >> 7
	yBytes[31] &= 0x7f
	// little-endian -> big.Int
	be := make([]byte, 32)
	for i := 0; i < 32; i++ {
		be[31-i] = yBytes[i]
	}
	y := new(big.Int).SetBytes(be)
	if y.Cmp(fieldP) >= 0 {
		return point{}, false
	}
	y2 := modMul(y, y)
	u := modSub(y2, big.NewInt(1))
	v := modAdd(modMul(curveD, y2), big.NewInt(1))
	x2 := modMul(u, modInv(v))
	exp := new(big.Int).Add(fieldP, big.NewInt(3))
	exp.Div(exp, big.NewInt(8))
	x := new(big.Int).Exp(x2, exp, fieldP)
	if modMul(x, x).Cmp(x2) != 0 {
		x = modMul(x, sqrtI)
	}
	if modMul(x, x).Cmp(x2) != 0 {
		return point{}, false
	}
	if x.Bit(0) != uint(sign) {
		x = modSub(big.NewInt(0), x)
	}
	return point{x, y, big.NewInt(1), modMul(x, y)}, true
}

func leScalar(b []byte) *big.Int {
	be := make([]byte, len(b))
	for i := range b {
		be[len(b)-1-i] = b[i]
	}
	return new(big.Int).SetBytes(be)
}

// VerifyStream verifies sig over the bytes read from message.
func VerifyStream(public ed25519.PublicKey, sig []byte, message io.Reader) bool {
	if len(sig) != ed25519.SignatureSize || len(public) != ed25519.PublicKeySize {
		return false
	}
	rBytes := sig[:32]
	s := leScalar(sig[32:64])
	if s.Cmp(groupL) >= 0 {
		return false
	}
	aPt, ok := pointDecompress(public)
	if !ok {
		return false
	}
	rPt, ok := pointDecompress(rBytes)
	if !ok {
		return false
	}
	h := sha512.New()
	h.Write(rBytes)
	h.Write(public)
	if message != nil {
		if _, err := io.Copy(h, message); err != nil {
			return false
		}
	}
	k := leScalar(h.Sum(nil))
	k.Mod(k, groupL)
	left := pointMul(s, basePnt)
	right := pointAdd(rPt, pointMul(k, aPt))
	return string(pointCompress(left)) == string(pointCompress(right))
}

// VerifyBytes is a convenience wrapper for small in-memory messages.
func VerifyBytes(public ed25519.PublicKey, sig, message []byte) bool {
	return VerifyStream(public, sig, bytesReader(message))
}

type sliceReader struct {
	b []byte
	i int
}

func bytesReader(b []byte) io.Reader { return &sliceReader{b: b} }

func (r *sliceReader) Read(p []byte) (int, error) {
	if r.i >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.i:])
	r.i += n
	return n, nil
}
