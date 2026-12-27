package tiktok

// defaultCookie 是没人传 cookie 时的兜底。
//
// 为什么非要带一串：TikTok 的风控会在没有 ttwid / msToken 的时候直接给一张验证页，
// 而不是直播页 —— 页面拿不到，后面抠 SIGI_STATE 就无从谈起。登录态倒不必需，
// 参考项目的这串里虽有 sessionid，但那早就过期了，匿名生效靠的就是这两个风控字段。
//
// 所以这里**刻意不带 sessionid / sid_tt / uid_tt 那几个身份字段**：它们的值是某个
// 人的账号凭证（即便在开源仓库里公开、且早已失效），把别人的身份 token 编进程序里
// 没有任何好处，带上反倒可能让人以为"我们已经替你登录了"。
//
// 值取自参考项目 DouyinLiveRecorder，属其公开源码的一部分；若这条默认值哪天被 TikTok
// 判失效，最直接的修法是让调用方传用户自己的 cookie（设置页导入 cookies.txt）。
const defaultCookie = "ttwid=1%7CM-rF193sJugKuNz2RGNt-rh6pAAR9IMceUSzlDnPCNI%7C1683274418%7Cf726d4947f2fc37fecc7aeb0cdaee52892244d04efde6f8a8edd2bb168263269; " +
	"tiktok_webapp_theme=light; " +
	"tt_chain_token=VWkygAWDlm1cFg/k8whmOg==; " +
	"passport_csrf_token=6e422c5a7991f8cec7033a8082921510; " +
	"passport_csrf_token_default=6e422c5a7991f8cec7033a8082921510; " +
	"d_ticket=f8c267d4af4523c97be1ccb355e9991e2ae06; " +
	"odin_tt=320b5f386cdc23f347be018e588873db7f7aea4ea5d1813681c3fbc018ea025dde957b94f74146dbc0e3612426b865ccb95ec8abe4ee36cca65f15dbffec0deff7b0e69e8ea536d46e0f82a4fc37d211; " +
	"cmpl_token=AgQQAPNSF-RO0rT04baWtZ0T_jUjl4fVP4PZYM2QPw; " +
	"store-idc=useast5; " +
	"store-country-code=us; " +
	"tt-target-idc=useast5; " +
	"tt_csrf_token=dD0EIH8q-pe3qDQsCyyD1jLN6KizJDRjOEyk; " +
	"msToken=KfJAVZ7r9D_QVeQlYAUZzDFbc1Yx-nZz6GF33eOxgd8KlqvTg1lF9bMXW7gFV-qW4MCgUwnBIhbiwU9kdaSpgHJCk-PABsHCtTO5J3qC4oCTsrXQ1_E0XtbqiE4OVLZ_jdF1EYWgKNPT2SnwGkQ="
