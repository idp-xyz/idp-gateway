// Package binaryvalidator 用锁定的 agentgateway 二进制做 --validate-only。
// 它不启动监听，校验失败时由调用方决定不写文件。
package binaryvalidator

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/routecompile/ports"
)

// Validator 调用本机的 agentgateway。LockFile 非空时先核对二进制的 SHA-256。
type Validator struct {
	Binary   string
	LockFile string
	// RunTimeout 是一次 --validate-only 的时限；0 用 DefaultRunTimeout。
	RunTimeout time.Duration
}

// DefaultRunTimeout：正常的 --validate-only 在 0.1 秒内返回（2000 条路由也不到 1.1 秒）。
const DefaultRunTimeout = 30 * time.Second

var (
	resourceLine = regexp.MustCompile(`(?m)^[ \t]*(cert|key|root|file):[ \t]*(?:'([^']*)'|([^ \t#]+))`)
	hostnameLine = regexp.MustCompile(`(?m)^[ \t]*hostname:[ \t]*(?:'([^']*)'|([^ \t#]+))`)
)

// Validate 在临时目录里准备配置引用的证书和 JWKS，然后只跑 --validate-only。
func (v Validator) Validate(ctx context.Context, yamlBytes []byte, tlsDir string, jwksFile string) error {
	if v.Binary == "" {
		return errors.New("agentgateway binary path is empty")
	}
	// 命令在临时目录里跑，带路径分隔符的相对路径要先按当前工作目录解成绝对路径；
	// 不带分隔符的名字交给 PATH 查找。锁文件在改目录之前读，不受影响。
	binary := v.Binary
	if strings.ContainsRune(binary, os.PathSeparator) || strings.ContainsRune(binary, '/') {
		abs, err := filepath.Abs(binary)
		if err != nil {
			return fmt.Errorf("agentgateway binary %q: %w", v.Binary, err)
		}
		if _, err := os.Stat(abs); err != nil {
			return fmt.Errorf("agentgateway binary %q: %w", v.Binary, err)
		}
		binary = abs
	}
	if v.LockFile != "" {
		if err := checkLock(binary, v.LockFile); err != nil {
			return err
		}
	}
	dir, err := os.MkdirTemp("", "routecompile-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), yamlBytes, 0o644); err != nil {
		return err
	}
	if err := materialize(dir, yamlBytes, tlsDir, jwksFile); err != nil {
		return err
	}
	limit := v.RunTimeout
	if limit <= 0 {
		limit = DefaultRunTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	// 42 同 application.PinnedExtAuthzLimit；适配器不引用 application 层，所以下面的说明里是字面量。
	cmd := exec.CommandContext(runCtx, binary, "--validate-only", "-f", "config.yaml")
	cmd.Dir = dir
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() == nil && errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%w: the agentgateway binary did not return within %s and was killed (a known deadlock of 1.7.0 --validate-only when more than 42 routes carry extAuthz)", ports.ErrRefused, limit)
		}
		if ctx.Err() != nil {
			return fmt.Errorf("agentgateway: %w", ctx.Err())
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			msg := strings.TrimSpace(string(out))
			if msg == "" {
				msg = exitErr.Error()
			}
			return fmt.Errorf("%w: %s", ports.ErrRefused, msg)
		}
		return fmt.Errorf("agentgateway: %w", err)
	}
	return nil
}

func checkLock(binary, lockPath string) error {
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return err
	}
	var lock struct {
		SHA256 map[string]string `json:"sha256"`
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		return fmt.Errorf("lock file: %w", err)
	}
	if len(lock.SHA256) == 0 {
		return fmt.Errorf("%w: lock file has no sha256 entries", ports.ErrRefused)
	}
	got, err := fileSHA256(binary)
	if err != nil {
		return err
	}
	for _, want := range lock.SHA256 {
		if strings.EqualFold(strings.TrimSpace(want), got) {
			return nil
		}
	}
	return fmt.Errorf("%w: agentgateway sha256 %s does not match %s", ports.ErrRefused, got, lockPath)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

type resource struct {
	kind string
	path string
}

func materialize(dir string, yamlBytes []byte, tlsDir, jwksFile string) error {
	text := string(yamlBytes)
	var refs []resource
	for _, match := range resourceLine.FindAllStringSubmatch(text, -1) {
		path := match[2]
		if path == "" {
			path = match[3]
		}
		refs = append(refs, resource{kind: match[1], path: path})
	}
	if len(refs) == 0 {
		return nil
	}
	hosts := []string{"gateway.idp.test"}
	seenHost := map[string]struct{}{"gateway.idp.test": {}}
	for _, match := range hostnameLine.FindAllStringSubmatch(text, -1) {
		host := match[1]
		if host == "" {
			host = match[2]
		}
		if _, ok := seenHost[host]; ok || host == "" {
			continue
		}
		seenHost[host] = struct{}{}
		hosts = append(hosts, host)
	}
	caPEM, certPEM, keyPEM, jwks, err := mint(hosts)
	if err != nil {
		return err
	}
	written := map[string]struct{}{}
	for _, ref := range refs {
		if _, ok := written[ref.path]; ok {
			continue
		}
		written[ref.path] = struct{}{}
		var body []byte
		switch {
		case ref.kind == "file" || strings.HasSuffix(ref.path, ".json"):
			body = jwks
		case ref.kind == "root":
			body = caPEM
		case ref.kind == "key":
			body = keyPEM
		default:
			body = certPEM
		}
		dest := filepath.Join(dir, filepath.FromSlash(ref.path))
		if err := putFile(dest, findExternal(ref.path, tlsDir, jwksFile), body); err != nil {
			return err
		}
	}
	return nil
}

func findExternal(rel, tlsDir, jwksFile string) string {
	if jwksFile != "" && strings.HasSuffix(rel, ".json") {
		if st, err := os.Stat(jwksFile); err == nil && !st.IsDir() {
			return jwksFile
		}
	}
	if tlsDir == "" {
		return ""
	}
	for _, candidate := range []string{filepath.Join(tlsDir, filepath.FromSlash(rel)), filepath.Join(tlsDir, filepath.Base(rel))} {
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate
		}
	}
	return ""
}

func putFile(dest, external string, generated []byte) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if external != "" {
		abs, err := filepath.Abs(external)
		if err != nil {
			return err
		}
		if err := os.Symlink(abs, dest); err == nil {
			return nil
		}
		data, err := os.ReadFile(external)
		if err != nil {
			return err
		}
		generated = data
	}
	return os.WriteFile(dest, generated, 0o644)
}

func mint(hosts []string) (caPEM, certPEM, keyPEM, jwks []byte, err error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	caTpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: "routecompile-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	leafTpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: hosts[0]},
		NotBefore:             caTpl.NotBefore,
		NotAfter:              caTpl.NotAfter,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		DNSNames:              hosts,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTpl, caTpl, &leafKey.PublicKey, caKey)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	key, err := validationRSAKey()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	jwks, err = json.Marshal(map[string]any{
		"keys": []any{map[string]any{
			"kty": "RSA", "kid": "routecompile", "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}},
	})
	return caPEM, certPEM, keyPEM, jwks, err
}

var (
	rsaOnce sync.Once
	rsaKey  *rsa.PrivateKey
	rsaErr  error
)

// validationRSAKey：JWKS 里的公钥只为让 --validate-only 读得通，不签任何东西。
// 分轮校验会调用很多次，2048 位的密钥生成每次要几百毫秒，所以一个进程里只生成一次。
func validationRSAKey() (*rsa.PrivateKey, error) {
	rsaOnce.Do(func() { rsaKey, rsaErr = rsa.GenerateKey(rand.Reader, 2048) })
	return rsaKey, rsaErr
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return big.NewInt(1)
	}
	return n
}
