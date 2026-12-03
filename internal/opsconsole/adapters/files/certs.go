package files

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/ports"
)

// Certs 读 pki 目录里的 *.crt 算还有几天到期。只读 .crt：mkpki.sh 把证书设成 0644、私钥 0600，控制台的账号
// 读得到证书、读不到私钥，而且它不需要读私钥（ADR-0031 决策 3）。
type Certs struct{}

var _ ports.Certs = Certs{}

// Certificates 实现 ports.Certs。一个文件读不成不影响别的：那一项带 Error。
func (Certs) Certificates(dir string, now time.Time) ([]ports.Certificate, error) {
	names, err := filepath.Glob(filepath.Join(dir, "*.crt"))
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	var out []ports.Certificate
	for _, name := range names {
		c := ports.Certificate{File: filepath.Base(name)}
		cert, err := readCert(name)
		if err != nil {
			c.Error = err.Error()
		} else {
			c.Subject = cert.Subject.CommonName
			c.NotAfter = cert.NotAfter.UTC().Format(time.RFC3339)
			// 向下取整的天数：还剩 3 天 23 小时显示 3，到期后为负数。
			c.DaysLeft = int(cert.NotAfter.Sub(now).Hours() / 24)
			if cert.NotAfter.Before(now) {
				c.DaysLeft = -int(now.Sub(cert.NotAfter).Hours()/24) - 1
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// readCert 读文件里的第一张证书。这个文件若是私钥会读不成证书：错误里不带文件内容。
func readCert(path string) (*x509.Certificate, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot be read")
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 1<<20))
	if err != nil {
		return nil, errors.New("cannot be read")
	}
	for {
		var block *pem.Block
		block, raw = pem.Decode(raw)
		if block == nil {
			return nil, errors.New("holds no certificate")
		}
		if block.Type == "CERTIFICATE" {
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				return nil, errors.New("holds an unparsable certificate")
			}
			return cert, nil
		}
	}
}
