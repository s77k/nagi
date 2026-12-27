# 抖音点播：给详情接口补 ArgusSecurityPlugin 要求的请求头。
#
# 背景（2026-12-27 实测，yt-dlp 2026.11.23）：r/aweme/v1/web/aweme/detail/
# 前挂了 Argus 网关，只带 cookies 会回 403 "Uifid Not Found" / "Signature Not
# Found"。社区结论（MediaCrawler、f2#443）是补两个头即可：
#   x-tt-argus: 1     网关当前不校验取值
#   uifid: <cookies 里的 UIFID 或 UIFID_TEMP>
#
# ⚠ 必须用 http.client 直接发，不能用 yt-dlp 的请求栈：urllib 会把头名写成
# "X-Tt-Argus"（首字母大写），而抖音网关按小写精确匹配，补了头照样 403。
# HTTP 代理走 http.client 的 set_tunnel；SOCKS 代理下退回直连（境内站默认直连）。
import http.client
import json
import ssl
import urllib.parse
import urllib.request

from yt_dlp.extractor.tiktok import DouyinIE
from yt_dlp.utils import ExtractorError, traverse_obj

_UA = 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36'
_DETAIL = '/aweme/v1/web/aweme/detail/?device_platform=webapp&aid=6383&aweme_id='


def _connection(proxy, timeout):
    ctx = ssl.create_default_context()
    if proxy and proxy.startswith(('http://', 'https://')):
        u = urllib.parse.urlsplit(proxy)
        conn = http.client.HTTPSConnection(u.hostname, u.port or 80, timeout=timeout, context=ctx)
        conn.set_tunnel('www.douyin.com', 443)
        return conn
    return http.client.HTTPSConnection('www.douyin.com', 443, timeout=timeout, context=ctx)


class _DouyinArgusIE(DouyinIE, plugin_name='nagi-douyin-argus'):
    def _real_extract(self, url):
        video_id = self._match_id(url)
        cookies = self._get_cookies(self._WEBPAGE_HOST)
        uifid = ''
        for name in ('UIFID', 'UIFID_TEMP'):
            c = cookies.get(name)
            if c and c.value:
                uifid = c.value
                break
        req = urllib.request.Request('https://www.douyin.com/')
        self._downloader.cookiejar.add_cookie_header(req)
        cookie = req.get_header('Cookie') or ''
        headers = {
            'User-Agent': _UA,
            'Referer': 'https://www.douyin.com/',
            'Accept': 'application/json, text/plain, */*',
            'Accept-Language': 'zh-CN,zh;q=0.9',
            'Accept-Encoding': 'identity',
            'x-tt-argus': '1',
        }
        if cookie:
            headers['Cookie'] = cookie
        if uifid:
            headers['uifid'] = uifid
        proxy = self._downloader.params.get('proxy') or ''
        conn = _connection(proxy if proxy not in ('__noproxy__', 'none') else '', 20)
        try:
            conn.request('GET', _DETAIL + video_id, headers=headers)
            resp = conn.getresponse()
            body = resp.read()
            status = resp.status
        finally:
            conn.close()
        if status != 200:
            self.report_warning(
                'Douyin detail HTTP %s: %s' % (status, body[:120].decode('utf-8', 'ignore')))
            if status == 403:
                raise ExtractorError(
                    'Fresh cookies (not necessarily logged in) are needed',
                    expected=not cookies.get('s_v_web_id'))
            raise ExtractorError('Douyin detail HTTP %s' % status, expected=True)
        try:
            data = json.loads(body.decode('utf-8'))
        except ValueError as e:
            raise ExtractorError('Douyin detail JSON parse error: %s' % e, expected=True)
        detail = traverse_obj(data, ('aweme_detail', {dict}))
        if not detail:
            raise ExtractorError(
                'Fresh cookies (not necessarily logged in) are needed',
                expected=not cookies.get('s_v_web_id'))
        return self._parse_aweme_video_app(detail)
