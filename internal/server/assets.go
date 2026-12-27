package server

// 静态资源的版本号。
//
// index.html 里原先写着三处 `?v=1029n`，每改一次前端就要手动改三处，漏一处就等于
// 让人拿着旧 app.js 继续跑（§12 #32 记过这颗坑，§14 那条"必须比对服务吐出的 md5"
// 也是为它设的）。现在改成：index.html 里放占位符 `@@ASSETV@@`，服务起来时按**内容**
// 算一个短哈希填进去 —— 前端代码一变，URL 就变，浏览器不可能再用旧的；没变时它是
// 稳定的，不会每天重新下载。

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
)

const assetVersionMarker = "@@ASSETV@@"

// assetVersionFiles 参与哈希的三份资源：少一个也照常起（favicon 可缺），但**绝不
// 因为算不出来就退回写死的版本号** —— 那正是这次要修掉的坑。
var assetVersionFiles = []string{"app.js", "style.css", "favicon.ico"}

// AssetVersion 是本服务实例所带前端资源的内容指纹（8 位十六进制）。
func (s *Server) AssetVersion() string {
	s.avOnce.Do(func() {
		h := sha256.New()
		for _, name := range assetVersionFiles {
			if b, err := fs.ReadFile(s.web, name); err == nil {
				h.Write(b)
			}
		}
		s.av = hex.EncodeToString(h.Sum(nil))[:8]
	})
	return s.av
}
