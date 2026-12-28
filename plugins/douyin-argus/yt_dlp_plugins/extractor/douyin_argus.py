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
#
# 2026-12-28 增补：DouyinIE 的 _VALID_URL 只认 /video/<id>，/music/<id>（原声/
# 音乐页，单音频）和 /note/<id>（图文帖）永远不会被匹配到。不能只在 override
# 子类改 _VALID_URL —— yt-dlp 用基类 DouyinIE 做 URL 分派，override 只替换
# 方法不换匹配规则。所以 /music/ 与 /note/ 各用一个独立的普通插件提取器；
# /video/ 继续走原来的 override。
import http.client
import json
import ssl
import urllib.parse
import urllib.request

from yt_dlp.extractor.tiktok import DouyinIE
from yt_dlp.utils import ExtractorError, traverse_obj

_UA = 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36'
_DETAIL = '/aweme/v1/web/aweme/detail/?device_platform=webapp&aid=6383&aweme_id='
_MUSIC = '/aweme/v1/web/music/detail/?device_platform=webapp&aid=6383&music_id='


def _connection(proxy, timeout):
    ctx = ssl.create_default_context()
    if proxy and proxy.startswith(('http://', 'https://')):
        u = urllib.parse.urlsplit(proxy)
        conn = http.client.HTTPSConnection(u.hostname, u.port or 80, timeout=timeout, context=ctx)
        conn.set_tunnel('www.douyin.com', 443)
        return conn
    return http.client.HTTPSConnection('www.douyin.com', 443, timeout=timeout, context=ctx)


def _fetch_json(ie, path, cookies, what):
    uifid = ''
    for name in ('UIFID', 'UIFID_TEMP'):
        c = cookies.get(name)
        if c and c.value:
            uifid = c.value
            break
    req = urllib.request.Request('https://www.douyin.com/')
    ie._downloader.cookiejar.add_cookie_header(req)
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
    proxy = ie._downloader.params.get('proxy') or ''
    conn = _connection(proxy if proxy not in ('__noproxy__', 'none') else '', 20)
    try:
        conn.request('GET', path, headers=headers)
        resp = conn.getresponse()
        body = resp.read()
        status = resp.status
    finally:
        conn.close()
    if status != 200:
        ie.report_warning(
            'Douyin %s HTTP %s: %s' % (what, status, body[:120].decode('utf-8', 'ignore')))
        if status == 403:
            raise ExtractorError(
                'Fresh cookies (not necessarily logged in) are needed',
                expected=not cookies.get('s_v_web_id'))
        raise ExtractorError('Douyin %s HTTP %s' % (what, status), expected=True)
    try:
        return json.loads(body.decode('utf-8'))
    except ValueError as e:
        raise ExtractorError('Douyin %s JSON parse error: %s' % (what, e), expected=True)


class _DouyinArgusIE(DouyinIE, plugin_name='nagi-douyin-argus'):
    def _real_extract(self, url):
        video_id = self._match_id(url)
        cookies = self._get_cookies(self._WEBPAGE_HOST)
        data = _fetch_json(self, _DETAIL + video_id, cookies, 'detail')
        detail = traverse_obj(data, ('aweme_detail', {dict}))
        if not detail:
            raise ExtractorError(
                'Fresh cookies (not necessarily logged in) are needed',
                expected=not cookies.get('s_v_web_id'))
        return self._parse_aweme_video_app(detail)


class DouyinMusicIE(DouyinIE):
    IE_NAME = 'douyin:music'
    _VALID_URL = r'https?://(?:www\.)?douyin\.com/music/(?P<id>[0-9]+)'

    def _real_extract(self, url):
        music_id = self._match_id(url)
        cookies = self._get_cookies(self._WEBPAGE_HOST)
        data = _fetch_json(self, _MUSIC + music_id, cookies, 'music detail')
        info = traverse_obj(data, ('music_info', {dict}))
        if not info:
            raise ExtractorError('Douyin music detail is empty', expected=True)
        audio_url = traverse_obj(info, ('play_url', 'url_list', 0, {str}))
        if not audio_url:
            raise ExtractorError('Douyin music has no downloadable audio url', expected=True)
        path = audio_url.split('?', 1)[0].lower()
        ext = 'mp3' if path.endswith('.mp3') else ('m4a' if path.endswith(('.m4a', '.mp4')) else 'mp3')
        thumb = traverse_obj(info, ('cover_large', 'url_list', 0, {str})) or \
            traverse_obj(info, ('cover_medium', 'url_list', 0, {str}))
        duration = info.get('duration')
        return {
            'id': str(music_id),
            'title': info.get('title') or '抖音原声',
            'uploader': info.get('author') or None,
            'duration': duration if isinstance(duration, (int, float)) and duration > 0 else None,
            'thumbnail': thumb,
            'url': audio_url,
            'ext': ext,
            'vcodec': 'none',
            'acodec': ext if ext != 'mp3' else 'mp3',
            'webpage_url': url,
        }


class DouyinNoteIE(DouyinIE):
    IE_NAME = 'douyin:note'
    _VALID_URL = r'https?://(?:www\.)?douyin\.com/note/(?P<id>[0-9]+)'

    def _real_extract(self, url):
        # 图文帖正文是 images，不是视频；说清楚让它落回图片通道，
        # 而不是被 generic 当成「不支持」或只剩背景音乐。
        raise ExtractorError(
            'Douyin note is an image post; use the image channel', expected=True)
