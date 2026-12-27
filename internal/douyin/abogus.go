package douyin

import (
	"time"
)

// 以下是 web 端 a_bogus 的移植，逐句对照参考实现 DouyinLiveRecorder/src/ab_sign.py。
// 它不加密任何有意义的数据，只是抖音用来证明「这个请求确实出自浏览器」的一串
// 混淆值 —— 所以这里每一步都得跟 JS/Python 版本按位一致，改一处就断。字节数组
// 一律按 latin-1 处理（参考实现在 chr/ord 的 0..255 上打转）。

// customsBase64 是四张魔改过的 base64 编码表，签名不同环节用不同的一张。
var customsBase64 = map[string]string{
	"s0": "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/=",
	"s1": "Dkdpgh4ZKsQB80/Mfvw36XI1R25+WUAlEi7NLboqYTOPuzmFjJnryx9HVGcaStCe=",
	"s2": "Dkdpgh4ZKsQB80/Mfvw36XI1R25-WUAlEi7NLboqYTOPuzmFjJnryx9HVGcaStCe=",
	"s3": "ckdp1h4ZKsUB80/Mfvw36XIgR25+WQAlEi7NLboqYTOPuzmFjJnryx9HVGcaStCe",
	"s4": "Dkdpgh2ZmsQB80/MfvV36XI1R45-WUAlEixNLwoqYTOPuzKFjJnry79HbGcaStCe",
}

// windowEnv 是浏览器环境指纹（分辨率/色深/时区等），参考实现写死了这串值，
// 抖音端也会按它来验签 —— 别改。
const windowEnv = "1920|1080|1920|1040|0|30|0|0|1872|92|1920|1040|1857|92|1|24|Win32"

// uaKey 是 UA 摘要环节的 RC4 密钥，等于 chr(0)+chr(1)+chr(14)。
var uaKey = []byte{0, 1, 14}

// bbKey 是主体 RC4 的密钥，等于 chr(121)。
var bbKey = []byte{121}

// rc4Encrypt 用 RC4 流密码异或。Go 标准库的 crypto/rc4 可用但已标记 deprecated，
// 为了不让它出现在 vet/lint 结果里，自己摆一遍 KSA+PRGA（二十行，且正好跟参考
// 实现的 Python 版逐句对齐，便于核对）。
func rc4Encrypt(data, key []byte) []byte {
	var s [256]byte
	for i := 0; i < 256; i++ {
		s[i] = byte(i)
	}
	var j byte
	for i := 0; i < 256; i++ {
		j += s[i] + key[i%len(key)]
		s[i], s[j] = s[j], s[i]
	}
	out := make([]byte, len(data))
	// i/j 在生成密钥流前必须归零 —— 这是标准 RC4 的规定，参考实现也是这么写的；
	// 沿用 KSA 收尾时的 j 会让整条流错位。
	j = 0
	var i byte
	for k, c := range data {
		i++
		j += s[i]
		s[i], s[j] = s[j], s[i]
		out[k] = c ^ s[(s[i]+s[j])&255]
	}
	return out
}

// resultEncrypt 是 variant-specified base64：不带 padding，字符表被换过。
func resultEncrypt(longStr []byte, table string) string {
	enc := customsBase64[table]
	masks := [4]int{16515072, 258048, 4032, 63}
	shifts := [4]int{18, 12, 6, 0}

	// ceil(len*4/3)：参考实现用浮点算，这里用整数避免位数误差。
	totalChars := (len(longStr)*4 + 2) / 3
	var sb []byte
	roundNum := 0
	longInt := getLongInt(roundNum, longStr)
	for i := 0; i < totalChars; i++ {
		if i/4 != roundNum {
			roundNum++
			longInt = getLongInt(roundNum, longStr)
		}
		idx := (longInt & masks[i%4]) >> shifts[i%4]
		sb = append(sb, enc[idx])
	}
	return string(sb)
}

// getLongInt 把三个字节当成一个 24 位整数（越界补 0）。
func getLongInt(round int, longStr []byte) int {
	i := round * 3
	c1, c2, c3 := 0, 0, 0
	if i < len(longStr) {
		c1 = int(longStr[i])
	}
	if i+1 < len(longStr) {
		c2 = int(longStr[i+1])
	}
	if i+2 < len(longStr) {
		c3 = int(longStr[i+2])
	}
	return c1<<16 | c2<<8 | c3
}

// generRandom 把两个随机数按奇偶位拆到四个字节里。
func generRandom(randomNum int, option [2]int) [4]int {
	byte1 := randomNum & 255
	byte2 := (randomNum >> 8) & 255
	return [4]int{
		(byte1 & 170) | (option[0] & 85),
		(byte1 & 85) | (option[0] & 170),
		(byte2 & 170) | (option[1] & 85),
		(byte2 & 85) | (option[1] & 170),
	}
}

// generateRandomStr 生成 12 字节前缀。参考实现里那三个小数是写死的「随机数」，
// (0.123456789/0.987654321/0.555555555)*10000 取整后就是 1234/9876/5555 ——
// 它们必须固定，否则每次签名的前缀都在跳。
func generateRandomStr() []byte {
	var out []byte
	for _, g := range []struct {
		num int
		opt [2]int
	}{{1234, [2]int{3, 45}}, {9876, [2]int{1, 0}}, {5555, [2]int{1, 5}}} {
		for _, b := range generRandom(g.num, g.opt) {
			out = append(out, byte(b))
		}
	}
	return out
}

// ABogus 给一段 query 签名。userAgent 必须是真正发起请求的那一个 ——
// 签名里埋了 UA 的摘要，UA 换了服务端就验不过。
func ABogus(urlSearchParams, userAgent string) string {
	return abogusAt(urlSearchParams, userAgent, msNow())
}

// abogusAt 把时间戳抽出来，好让测试拿固定输入钉住整条链路。
func abogusAt(urlSearchParams, userAgent string, startMs int64) string {
	body := generateRC4BBStr(urlSearchParams, userAgent, startMs)
	return resultEncrypt(append(generateRandomStr(), body...), "s4") + "="
}

// msNow 单独拎出来，是为了让 ABogus 保持在「签名=当前毫秒时间戳」这一层上可读。
func msNow() int64 { return time.Now().UnixMilli() }

// generateRC4BBStr 组装 44 字节的混合数据来源（时间戳、参数指纹、UA 摘要、
// 环境长度），最后过一遍 RC4。这个数组的下标是参考实现里的编号，保留编号
// 才能对得上 —— 别把它当成可重排的普通字节数组。
func generateRC4BBStr(urlSearchParams, userAgent string, startMs int64) []byte {
	// 1: query 后缀再套一层
	querySum := sm3Sum(sm3Sum([]byte(urlSearchParams + "cus")))
	// 2: 只哈希后缀
	cus := sm3Sum(sm3Sum([]byte("cus")))
	// 3: UA 先 RC4 再 variant-base64 再哈希
	uaSum := sm3Sum([]byte(resultEncrypt(rc4Encrypt([]byte(userAgent), uaKey), "s3")))

	startTime := startMs
	endTime := startMs + 100
	b := make(map[int]int64, 64)
	b[8] = 3
	b[10] = endTime
	b[18] = 44
	b[16] = startTime

	// 时间戳拆字节：比 32 位宽的部分也要带上，否则服务端对不上。
	b[20], b[21], b[22], b[23] = splitToBytes(startTime)[0], splitToBytes(startTime)[1], splitToBytes(startTime)[2], splitToBytes(startTime)[3]
	b[24] = (startTime >> 32) & 255
	b[25] = (startTime >> 40) & 255

	// arguments 固定 [0, 1, 14]
	arg0 := splitToBytes(0)
	b[26], b[27], b[28], b[29] = arg0[0], arg0[1], arg0[2], arg0[3]
	b[30] = (1 / 256) & 255
	b[31] = (1 % 256) & 255
	arg1 := splitToBytes(1)
	b[32], b[33] = arg1[0], arg1[1]
	arg2 := splitToBytes(14)
	b[34], b[35], b[36], b[37] = arg2[0], arg2[1], arg2[2], arg2[3]

	// 三个摘要各取一两个字节当「盐」
	b[38] = int64(querySum[21])
	b[39] = int64(querySum[22])
	b[40] = int64(cus[21])
	b[41] = int64(cus[22])
	b[42] = int64(uaSum[23])
	b[43] = int64(uaSum[24])

	end := splitToBytes(endTime)
	b[44], b[45], b[46], b[47] = end[0], end[1], end[2], end[3]
	b[48] = b[8]
	b[49] = (endTime >> 32) & 255
	b[50] = (endTime >> 40) & 255

	const pageID = 110624
	const aid = 6383
	b[51] = pageID
	page := splitToBytes(pageID)
	b[52], b[53], b[54], b[55] = page[0], page[1], page[2], page[3]
	b[56] = aid
	b[57] = aid & 255
	b[58] = (aid >> 8) & 255
	b[59] = (aid >> 16) & 255
	b[60] = (aid >> 24) & 255

	b[64] = int64(len(windowEnv))
	b[65] = int64(len(windowEnv)) & 255
	b[66] = int64((len(windowEnv) >> 8) & 255)
	b[69], b[70], b[71] = 0, 0, 0

	//  checksum 是按固定顺序异或出来的一位校验
	b[72] = b[18] ^ b[20] ^ b[26] ^ b[30] ^ b[38] ^ b[40] ^ b[42] ^ b[21] ^ b[27] ^ b[31] ^
		b[35] ^ b[39] ^ b[41] ^ b[43] ^ b[22] ^ b[28] ^ b[32] ^ b[36] ^ b[23] ^ b[29] ^
		b[33] ^ b[37] ^ b[44] ^ b[45] ^ b[46] ^ b[47] ^ b[48] ^ b[49] ^ b[50] ^ b[24] ^
		b[25] ^ b[52] ^ b[53] ^ b[54] ^ b[55] ^ b[57] ^ b[58] ^ b[59] ^ b[60] ^ b[65] ^
		b[66] ^ b[70] ^ b[71]

	order := []int{
		18, 20, 52, 26, 30, 34, 58, 38, 40, 53, 42, 21,
		27, 54, 55, 31, 35, 57, 39, 41, 43, 22, 28, 32,
		60, 36, 23, 29, 33, 37, 44, 45, 59, 46, 47, 48,
		49, 50, 24, 25, 65, 66, 70, 71,
	}
	bb := make([]byte, 0, len(order)+len(windowEnv)+1)
	for _, k := range order {
		bb = append(bb, byte(b[k]))
	}
	bb = append(bb, windowEnv...)
	bb = append(bb, byte(b[72]))

	return rc4Encrypt(bb, bbKey)
}

// splitToBytes 把一个整数拆成 4 个字节（大端），超出 32 位的部分会被 &255 吃掉。
func splitToBytes(num int64) [4]int64 {
	return [4]int64{(num >> 24) & 255, (num >> 16) & 255, (num >> 8) & 255, num & 255}
}
