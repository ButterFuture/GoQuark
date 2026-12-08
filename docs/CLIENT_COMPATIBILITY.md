# PC client compatibility

The current target is the macOS PC client 3.24.0 (Chrome 112.0.5615.165,
Electron 24.1.3.8). This is a compatibility target, not a claim that GoQuark
reproduces its security component or Chromium's entire network stack.

Status against the 2026-10-28 difference report:

| Item | Current behavior |
|------|------------------|
| D1, D6, D9 | Shared session UA, explicit CDN UA and renderer API headers |
| D2 | Version parameter and persistent local GUID; an official WSGUID can be supplied, but generation remains unavailable |
| D3 | Encrypted login id if supplied, stable GUID fallback otherwise |
| D4 | Forward encrypted id and `uc_param_str` when supplied; encrypted-id generation remains unavailable |
| D5 | The client's TLS ClientHello, HTTP/2 connection preface and header order |
| D7, D8 | Membership tiers, shared twelve-request cap and 8 MiB partition threshold |
| D10 | Origin and Referer are the pan site on every host, the only Origin `drive-pc` accepts |

## Device identity and login

New `device.uc_guid` values are random UUID v4 strings, saved once in
`config.json`. Existing values, including the older 32-character hexadecimal
GUIDs and 24-character `machine_id`, are kept. An incomplete old profile gains
only its missing fields, keeping its existing identifiers and login session.
Subsequent starts, device renames and logout keep those identifiers too.

The API sends `ve=3.24.0` and uses `device.wsguid` as `ut` when an official
security component has supplied that value. Otherwise it uses `uc_guid` as
a stable compatibility fallback. GoQuark does not generate `QUARK_WSGUID`.
An endpoint's explicit nonempty parameters take priority; empty values are
filled after merging the URL and caller parameters. Repeated query values
are preserved.

A missing or invalid device name now uses the host's actual username and,
on macOS, `system_profiler`'s Model Name; on Windows it uses WMIC's
Manufacturer. Each part is cut to 20 characters plus `...`. Hardware queries
time out after three seconds, falling back to `Mac <user>` or
`Windows <user>`; Linux uses `Linux <user>`. A missing username becomes
`用户`. Valid saved names stay unchanged. This changes the name only: the
other new-profile fields still describe the existing macOS compatibility
profile, rather than promising a complete description of the host hardware.

The login page's encrypted UTDID is a different value. GoQuark cannot
generate it. If an official security component has supplied one, it can be
stored as `device.login_ut`. App QR login uses it, and WeChat forwards it
with `uc_param_str=utprfr` on the login page and authorize request, preserving
the full login page URL in `redirect_uri`. Treat it as private device data.
Without it, app QR login uses `uc_guid` as its stable compatibility fallback;
WeChat omits both encrypted-id parameters instead of passing a raw GUID as
an encrypted value. Acceptance of the fallback still depends on the server.

`device.wsguid` and `device.login_ut` have separate scopes and must not be
substituted for each other. They stay out of CLI and MCP device displays;
the stored values are kept. The local GUID is not an encrypted `guid`
parameter. No fake encryption or signature is generated.

## Signing and encrypted GUIDs

The 2026-11-11 audit also asks for security-component operation 13800 and a
`client_info` parameter. `ClientInfoString` already provides the diagnostic
format, but the supplied material does not establish which requests require
it or which exact parameters a signature covers. No verified signing or
GUID-encryption component is available in this project. Adding those fields
to every request, treating a local GUID as ciphertext, or inventing a signing
algorithm would not implement that contract.

A component integration needs the actual signing/encryption interface and
per-endpoint rules, including empty values, encoding, repeated parameters
and whether URL or body fields are covered. Existing `login_ut` and `wsguid`
inputs accept values generated outside GoQuark; they do not implement that
component.

## Transport and headers

Every request to Quark leaves through one session transport, which sets the
PC session User-Agent itself: API, login, CDN and any later channel (uploads,
reports) share it, including the `quark-cloud-drive/3.24.0` product token and
the channel suffix. JSON API and login requests also carry the macOS client
hints, `Accept-Language: zh-CN,zh;q=0.9`, `Accept-Encoding: gzip, deflate, br`
and fetch metadata with `Sec-Fetch-Site: cross-site` on every host. Origin
and Referer are `https://pan.quark.cn` on every host, without a trailing
slash: `drive-pc.quark.cn` answers any other Origin with 403 "Invalid CORS
request". WeChat's own
pages keep the Referer chain of the login window.

HTTPS uses uTLS 1.8.2 with Chrome 112's ClientHello adjusted to the client's:
TLS 1.3 down to 1.0 offered (1.2 is the lowest accepted), no certificate
compression, padding to 512 bytes, ALPN `http/1.1, h2`, and no pre-shared key
on a first connection. The server chooses the protocol; the Quark API, login
and CDN hosts choose HTTP/2. An HTTP/2 connection opens with SETTINGS
`1=65536, 2=0, 3=1000, 4=6291456, 6=262144` and a connection WINDOW_UPDATE of
15663105, and sends pseudo-headers as `:method, :authority, :scheme, :path`.
Request headers follow Chrome 112's fetch order on both protocols; that order
is Chrome's, not taken from a capture of the client. A server that selects
HTTP/1.1 is served on the same connection that learned it. Connections are
pooled. HTTP(S) CONNECT and SOCKS proxies from the usual proxy environment
variables still apply, including `NO_PROXY`. Certificate verification
remains enabled.

Compression is not negotiated by the transport. A request that names
encodings gets its gzip, deflate or brotli response decoded; CDN requests ask
for `identity` and are passed through as sent.

HPACK encoding choices and flow-control timing are the HTTP/2 library's. The
update check talks to the release host, not to Quark, and keeps its own
User-Agent and a plain client.

## Downloads

The member endpoint is queried once per client session. `NORMAL`, unknown
membership and lookup failures use at most 4 part workers; `VIP`, `Z_VIP`,
`SUPER_VIP` and `SVIP` use at most 12. The configured `concurrency` and any
per-download concurrency value can reduce this limit. Twelve response-body
slots are shared across downloads in the process, including client rebinds
after a cookie rotation. The default download service shares that cap among
the CLI, MCP and TUI. `max_downloads` still controls how many files run.

New downloads below 8 MiB use one stream with resume; 8 MiB and above use
4 MiB parts by default. A partial 4–8 MiB multipart download made by an
older build resumes from its part map. A server ignoring Range makes a
single-stream resume restart; an inconsistent Content-Range is rejected
before the existing file is changed.

## Verification boundary

Local regression tests cover identity migration, system-name fallbacks,
UUID v4 generation, private identity redaction, concurrent cookie rotation,
public query parameters,
encrypted-id forwarding, the ClientHello, the HTTP/2 preface, header order
on both protocols, response decoding, HTTP/2 and HTTP/1.1 with connection reuse, proxy
tunnelling, certificate rejection, membership limits, the total request
cap, the 8 MiB boundary and resume compatibility. They do not establish that
Quark accepts a login, that the local GUID equals an official WSGUID, or
that the complete network fingerprint matches a real client.
