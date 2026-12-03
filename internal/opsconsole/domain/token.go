// Package domain 是运维控制台的规则（docs/adr/ADR-0031.md 决策 2）：访问令牌怎么验、谁是操作员谁是查看者、
// 理由怎么算合格、池清单的形状。这里不做 I/O，所以验令牌用的密钥集是调用方读好交进来的字节。
package domain

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

// Leeway 是校验 exp 与 nbf 时容的时钟偏差。控制台与 Gatekeeper 不在一台机器上时偏差是常事；
// 30 秒够吸收它，又短到不会让一个过期的令牌多活到有意义的时间（令牌本身 600 秒）。
const Leeway = 30 * time.Second

// MaxTokenBytes 是一个令牌最长多少字节：超过的不解析，免得一个超长头拖慢验签之前的解码。
const MaxTokenBytes = 8 << 10

// MaxSubjectBytes 是 sub 最长多少字节。它会写进审计、传给限流服务，所以有上限、不许控制字符。
const MaxSubjectBytes = 256

// ErrUnauthenticated 是令牌不合格的统一错误。调用方只需要知道「401」；具体哪一步没过只写进日志，不回给客户端。
var ErrUnauthenticated = errors.New("opsconsole: token not accepted")

// KeySet 是一份 JWKS 里的 RSA 公钥，按 kid 索引。空集是合法的：gateway-control sync-jwks 在
// 同步超过允许的陈旧时间之后会把文件写成 {"keys":[]}（失败关闭），读到它就是谁的令牌都不认。
type KeySet struct {
	keys map[string]*rsa.PublicKey
}

// Len 是密钥的个数。
func (k KeySet) Len() int { return len(k.keys) }

type jwkDocument struct {
	Keys []struct {
		Kty string `json:"kty"`
		Kid string `json:"kid"`
		Use string `json:"use"`
		Alg string `json:"alg"`
		N   string `json:"n"`
		E   string `json:"e"`
	} `json:"keys"`
}

// ParseKeySet 读一份 JWKS。只收 RSA 且不小于 2048 位的签名用公钥；别的种类的键略过（Hydra 的集里
// 可能还有别的），读不懂的整份拒绝。
func ParseKeySet(raw []byte) (KeySet, error) {
	var doc jwkDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		return KeySet{}, errors.New("jwks: malformed JSON")
	}
	set := KeySet{keys: map[string]*rsa.PublicKey{}}
	for _, key := range doc.Keys {
		if key.Kty != "RSA" || key.Kid == "" || (key.Use != "" && key.Use != "sig") || (key.Alg != "" && key.Alg != "RS256") {
			continue
		}
		n, err1 := base64.RawURLEncoding.DecodeString(key.N)
		e, err2 := base64.RawURLEncoding.DecodeString(key.E)
		if err1 != nil || err2 != nil || len(n) == 0 || len(e) == 0 || len(e) > 4 {
			return KeySet{}, fmt.Errorf("jwks: key %q is not a valid RSA public key", key.Kid)
		}
		exponent := 0
		for _, b := range e {
			exponent = exponent<<8 | int(b)
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: exponent}
		if pub.N.BitLen() < 2048 || exponent < 3 {
			return KeySet{}, fmt.Errorf("jwks: key %q is too weak", key.Kid)
		}
		set.keys[key.Kid] = pub
	}
	return set, nil
}

// Verifier 是验令牌要对上的三样：签发者、控制台自己的受众、时钟。
type Verifier struct {
	Issuer   string
	Audience string
}

// Claims 是验过的令牌里控制台用得到的。
type Claims struct {
	Subject string
	Expires time.Time
}

type header struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
}

type payload struct {
	Iss string          `json:"iss"`
	Sub string          `json:"sub"`
	Aud json.RawMessage `json:"aud"`
	Exp *float64        `json:"exp"`
	Nbf *float64        `json:"nbf"`
}

// Verify 验一个紧凑序列化的 JWT：只认 RS256（alg 写什么都不改变这一点，none 和 HS256 一律拒绝，
// 免得拿公钥当 HMAC 密钥的老把戏），签名对得上 kid 指的那把公钥，iss、aud 精确相等，exp 必须有，
// 带 nbf 就要过了；时间都容 Leeway。返回的错误都是 ErrUnauthenticated 的包装。
func (v Verifier) Verify(token string, keys KeySet, now time.Time) (Claims, error) {
	fail := func(why string) (Claims, error) { return Claims{}, fmt.Errorf("%w: %s", ErrUnauthenticated, why) }
	if token == "" || len(token) > MaxTokenBytes {
		return fail("size")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return fail("shape")
	}
	var h header
	if raw, err := base64.RawURLEncoding.DecodeString(parts[0]); err != nil || json.Unmarshal(raw, &h) != nil {
		return fail("header")
	}
	if h.Alg != "RS256" {
		return fail("alg")
	}
	pub, ok := keys.keys[h.Kid]
	if h.Kid == "" || !ok {
		return fail("kid")
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return fail("signature")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], signature) != nil {
		return fail("signature")
	}
	var p payload
	if raw, err := base64.RawURLEncoding.DecodeString(parts[1]); err != nil || json.Unmarshal(raw, &p) != nil {
		return fail("payload")
	}
	if v.Issuer == "" || p.Iss != v.Issuer {
		return fail("issuer")
	}
	if !audienceHas(p.Aud, v.Audience) {
		return fail("audience")
	}
	if p.Exp == nil || !now.Before(unix(*p.Exp).Add(Leeway)) {
		return fail("expired")
	}
	if p.Nbf != nil && now.Add(Leeway).Before(unix(*p.Nbf)) {
		return fail("not yet valid")
	}
	if err := ValidateSubject(p.Sub); err != nil {
		return fail("subject")
	}
	return Claims{Subject: p.Sub, Expires: unix(*p.Exp)}, nil
}

func unix(seconds float64) time.Time {
	return time.Unix(int64(seconds), 0).UTC()
}

// audienceHas：aud 可以是字符串，也可以是字符串数组（RFC 7519）。精确相等，不做前缀或大小写折叠。
func audienceHas(raw json.RawMessage, want string) bool {
	if want == "" || len(raw) == 0 {
		return false
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return one == want
	}
	var many []string
	if json.Unmarshal(raw, &many) != nil {
		return false
	}
	for _, a := range many {
		if a == want {
			return true
		}
	}
	return false
}

// ValidateSubject：sub 非空、不超长、没有控制字符。
func ValidateSubject(sub string) error {
	if sub == "" || len(sub) > MaxSubjectBytes {
		return errors.New("subject must be 1 to 256 bytes")
	}
	for _, r := range sub {
		if r < 0x20 || r == 0x7f {
			return errors.New("subject has control characters")
		}
	}
	return nil
}
