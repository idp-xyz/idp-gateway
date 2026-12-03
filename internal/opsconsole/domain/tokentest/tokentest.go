// Package tokentest 给测试造 RS256 令牌与 JWKS。产品代码不导入它。
package tokentest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
)

// Issuer 是一把签发用的密钥。
type Issuer struct {
	Key *rsa.PrivateKey
	KID string
}

// New 生成一把 2048 位密钥。
func New(kid string) *Issuer {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return &Issuer{Key: key, KID: kid}
}

// JWKS 是只含这把公钥的 JWK Set。
func (i *Issuer) JWKS() []byte {
	doc := map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "kid": i.KID, "use": "sig", "alg": "RS256",
		"n": base64.RawURLEncoding.EncodeToString(i.Key.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(i.Key.E)).Bytes()),
	}}}
	raw, _ := json.Marshal(doc)
	return raw
}

// Sign 签一个令牌，claims 原样放进载荷。
func (i *Issuer) Sign(claims map[string]any) string {
	return i.SignWith("RS256", claims)
}

// SignWith 同 Sign，但头里的 alg 可以指定（测试 alg 混淆用；签名始终是 RS256 的）。
func (i *Issuer) SignWith(alg string, claims map[string]any) string {
	header, _ := json.Marshal(map[string]string{"alg": alg, "kid": i.KID, "typ": "JWT"})
	payload, _ := json.Marshal(claims)
	signing := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(signing))
	signature, err := rsa.SignPKCS1v15(rand.Reader, i.Key, crypto.SHA256, digest[:])
	if err != nil {
		panic(err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(signature)
}
