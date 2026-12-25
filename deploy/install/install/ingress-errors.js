// 入口池给调用方的报错：同一个 JSON 形状、同一个请求编号（ADR-0038）。由 mkfront.py 原样放到池的 deploy/ 里，
// front 的 nginx 用 njs 模块装它；只有规格写了 pool.caller_errors: "JSON" 的池才有。
//
//   {"error":{"code":"token_expired","message":"..."},"request_id":"<32 个十六进制字符>"}
//
// 改写的只有池自己答的错：网关、限流服务、桥和 front。应用答的一个字节都不动。谁答的看网关写的 X-Idp-Answered-By
// （internal/routecompile/domain/ingress.go；应用自己写的同名头会被盖掉）：backend 原样放行，gateway 换掉，没有的是
// 还没选到应用就拒绝了的，看它像不像网关（text/plain，或者连类型都没有：限流服务连不上时的 503 就是这样）或限流服务
// （X-Idp-Reason）写的，不像也原样放行：宁可少改一个，不改错一个。
// front 再把这个头去掉，调用方看不到。

const CODES = {
  bad_request: 'The request could not be read.',
  token_missing: 'Send an access token in the Authorization header: Bearer <token>.',
  token_expired: 'The access token has expired. Get a new one and send the request again.',
  token_invalid: 'The access token was not accepted: its signature, issuer or audience is not valid for this API.',
  token_without_subject: 'The access token does not say who the caller is (claim sub).',
  caller_blocked: 'This caller is blocked. Contact the operator of this API.',
  route_not_allowed: 'This operation is not open to this caller. Contact the operator of this API.',
  api_not_found: 'No API is published under this path prefix.',
  route_not_found: 'No operation is published for this method and path.',
  body_too_large: 'The request body is larger than this API accepts.',
  rate_limited: 'Too many requests. Wait for the number of seconds in Retry-After, then try again.',
  service_unavailable: 'The service behind this API cannot be reached right now. Try again later.',
  service_timeout: 'The service behind this API did not answer in time.',
  gateway_error: 'The gateway could not serve this request.',
};

// 限流服务的原因码（X-Idp-Reason）对应的 code；原因码本身照旧留在正文和头里。
const REASONS = {
  RATE_LIMITED: 'rate_limited',
  CALLER_BLOCKED: 'caller_blocked',
  ROUTE_NOT_ALLOWED: 'route_not_allowed',
  UNAUTHENTICATED: 'token_without_subject',
};

function has(table, name) {
  return Object.prototype.hasOwnProperty.call(table, name);
}

// 令牌说自己几时过期。这里不验签：网关已经拒绝了它，这只决定告诉调用方哪一句，而且只用调用方自己送来的东西。
function expired(authorization) {
  try {
    const parts = authorization.replace(/^bearer +/i, '').split('.');
    const exp = JSON.parse(Buffer.from(parts[1], 'base64url').toString()).exp;
    return parts.length === 3 && typeof exp === 'number' && exp * 1000 < Date.now();
  } catch (e) {
    return false;
  }
}

function codeOf(r, reason) {
  if (reason) {
    return has(REASONS, reason) ? REASONS[reason] : 'gateway_error';
  }
  switch (r.status) {
  case 400: return 'bad_request';
  case 401: {
    const sent = r.headersIn.Authorization;
    if (!sent) { return 'token_missing'; }
    return expired(sent) ? 'token_expired' : 'token_invalid';
  }
  case 403: return 'token_without_subject';   // 入口路由上只有一条授权规则：令牌要有合格的 sub
  case 404: return 'route_not_found';
  case 502:                                  // 桥答的：它连不上应用
  case 503: return 'service_unavailable';
  case 504: return 'service_timeout';
  default: return 'gateway_error';
  }
}

function render(r, code, reason) {
  const doc = { error: { code: code, message: CODES[code] }, request_id: r.variables.request_id };
  if (reason) {
    // 限流服务以前的正文就是这三项，照着它们写的客户端不用改。
    doc.decision_id = r.variables.upstream_http_x_idp_decision_id || '';
    doc.result = 'DENY';
    doc.reason_code = reason;
  }
  return JSON.stringify(doc) + '\n';
}

// 头先于正文发出，长度要在这里定下：正文整个算好放进 $ig_error，body 里只是送出去。
function header(r) {
  const by = r.variables.upstream_http_x_idp_answered_by || '';
  if (r.status < 400 || by === 'backend') { return; }
  const reason = by ? '' : r.variables.upstream_http_x_idp_reason || '';
  if (!by && !reason && !String(r.headersOut['Content-Type'] || 'text/plain').startsWith('text/plain')) { return; }
  const code = codeOf(r, reason);
  const text = render(r, code, reason);
  r.variables.ig_error = text;
  r.headersOut['Content-Type'] = 'application/json';
  r.headersOut['Content-Length'] = String(Buffer.byteLength(text));
  if (r.status === 401 && !reason) {
    r.headersOut['WWW-Authenticate'] = code === 'token_missing' ? 'Bearer' : 'Bearer error="invalid_token"';
  }
}

function body(r, data, flags) {
  if (!r.variables.ig_error) { r.sendBuffer(data, flags); return; }
  if (flags.last) { r.sendBuffer(r.variables.ig_error, flags); }
}

// front 自己答的（没到网关，或者网关没有答）。
function own(status, code) {
  return function (r) {
    r.headersOut['Content-Type'] = 'application/json';
    r.return(status, render(r, code, ''));
  };
}

const e400 = own(400, 'bad_request');
const e404 = own(404, 'api_not_found');
const e413 = own(413, 'body_too_large');
const e502 = own(502, 'gateway_error');
const e504 = own(504, 'service_timeout');

export default { header, body, e400, e404, e413, e502, e504 };
