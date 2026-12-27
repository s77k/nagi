// Package douyin 自己问出抖音直播的真实流地址与画质档位。
//
// 为什么需要它：yt-dlp 的 Douyin 抽取器走网页解析路线，2026-10 实测已被抖音的
// 验证页挡死，抖音直播等于不可用。这里改走抖音官方的 webcast 开放接口，绕过
// 网页 DOM —— 但那条接口带 a_bogus 签名风控，所以本包必须自己实现 SM3 + RC4
// 的签名算法（见 abogus.go）。
//
// 算法依据：公开流传的 web 端 a_bogus（非 X-Bogus）。它与 User-Agent 强绑定，
// 换一个 UA 签名就对不上 —— 所以下面所有请求共用同一个 UA 常量。
package douyin

import "math/bits"

// SM3 是国密哈希（GB/T 32905），256 位摘要。Go 标准库没有，抖音却拿它当
// a_bogus 的摘要环节，只能自带一个 —— 这是本包唯一「发明轮子」的地方，
// 用官方测试向量（"abc"）钉住了正确性。
type sm3 struct {
	reg   [8]uint32
	block [64]byte
	n     int   // 未填满的尾部字节数
	total int64 // 已写入的总字节数，用于补长度
}

var sm3IV = [8]uint32{
	0x7380166F, 0x4914B2B9, 0x172442D7, 0xDA8A0600,
	0xA96F30BC, 0x163138AA, 0xE38DEE4D, 0xB0FB0E4E,
}

func newSM3() *sm3 {
	d := &sm3{reg: sm3IV}
	return d
}

func (d *sm3) write(p []byte) {
	d.total += int64(len(p))
	for len(p) > 0 {
		c := copy(d.block[d.n:], p)
		d.n += c
		p = p[c:]
		if d.n == len(d.block) {
			d.compress(d.block[:])
			d.n = 0
		}
	}
}

// Sum 返回 32 字节摘要。它不是 hash.Hash.Sum 那套「追加」语义 ——
// 参考实现每次算完就把寄存器复位了，这里一并复位，方便同一个实例连着用。
func (d *sm3) Sum() []byte {
	// 补位：0x80 + 若干 0x00 + 64 位比特长度（大端）。
	var tail [128]byte
	n := copy(tail[:], d.block[:d.n])
	tail[n] = 0x80
	n++
	for n%64 != 56 {
		tail[n] = 0
		n++
	}
	bits := uint64(d.total) * 8
	for i := 0; i < 8; i++ {
		tail[n+i] = byte(bits >> (56 - 8*i))
	}
	n += 8

	for i := 0; i < n; i += 64 {
		d.compress(tail[i : i+64])
	}
	out := make([]byte, 0, 32)
	for _, v := range d.reg {
		out = append(out, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
	}
	d.reset()
	return out
}

func (d *sm3) reset() {
	d.reg = sm3IV
	d.block = [64]byte{}
	d.n = 0
	d.total = 0
}

// sm3Sum 是一次性摘要，方便对中间结果再套一层 SM3。
func sm3Sum(p []byte) []byte {
	d := newSM3()
	d.write(p)
	return d.Sum()
}

func rotl32(x uint32, n int) uint32 {
	n %= 32
	if n == 0 {
		return x
	}
	return bits.RotateLeft32(x, n)
}

// ff / gg 是布尔函数，前后 16/48 轮用不同的式子。SM3 的设计决定了 0..15 轮
// 用异或式、16..63 轮用择多式（FF）与选择式（GG）。
func ff(j int, x, y, z uint32) uint32 {
	if j < 16 {
		return x ^ y ^ z
	}
	return (x & y) | (x & z) | (y & z)
}

func gg(j int, x, y, z uint32) uint32 {
	if j < 16 {
		return x ^ y ^ z
	}
	return (x & y) | (^x & z)
}

func tj(j int) uint32 {
	if j < 16 {
		return 0x79CC4519
	}
	return 0x7A879D8A
}

func (d *sm3) compress(block []byte) {
	var w [68]uint32
	var w1 [64]uint32
	for i := 0; i < 16; i++ {
		j := i * 4
		w[i] = uint32(block[j])<<24 | uint32(block[j+1])<<16 | uint32(block[j+2])<<8 | uint32(block[j+3])
	}
	for j := 16; j < 68; j++ {
		a := w[j-16] ^ w[j-9] ^ rotl32(w[j-3], 15)
		a = a ^ rotl32(a, 15) ^ rotl32(a, 23)
		w[j] = a ^ rotl32(w[j-13], 7) ^ w[j-6]
	}
	for j := 0; j < 64; j++ {
		w1[j] = w[j] ^ w[j+4]
	}

	a, b, c, dd, e, f, g, h := d.reg[0], d.reg[1], d.reg[2], d.reg[3], d.reg[4], d.reg[5], d.reg[6], d.reg[7]
	for j := 0; j < 64; j++ {
		ss1 := rotl32(rotl32(a, 12)+e+rotl32(tj(j), j), 7)
		ss2 := ss1 ^ rotl32(a, 12)
		tt1 := ff(j, a, b, c) + dd + ss2 + w1[j]
		tt2 := gg(j, e, f, g) + h + ss1 + w[j]

		dd = c
		c = rotl32(b, 9)
		b = a
		a = tt1
		h = g
		g = rotl32(f, 19)
		f = e
		e = tt2 ^ rotl32(tt2, 9) ^ rotl32(tt2, 17)
	}
	d.reg[0] ^= a
	d.reg[1] ^= b
	d.reg[2] ^= c
	d.reg[3] ^= dd
	d.reg[4] ^= e
	d.reg[5] ^= f
	d.reg[6] ^= g
	d.reg[7] ^= h
}
