package files

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

// maxDocsStatusBytes：那份结果只有几个字段。
const maxDocsStatusBytes = 64 << 10

// DocsFiles 是 ports.DocsFiles（ADR-0044）。两个目录各由一边写：接口清单的归控制台，结果的归写网页的账号。
type DocsFiles struct{ source, status string }

// NewDocsFiles 给出这两个文件的那一个。
func NewDocsFiles(source, status string) *DocsFiles {
	return &DocsFiles{source: source, status: status}
}

// WriteSource 换掉整份接口清单，0640：组是写网页的账号（目录是 setgid 的）。
func (f *DocsFiles) WriteSource(raw []byte) error { return replaceFile(f.source, raw) }

// Status 读结果。符号链接、不是普通文件、太大的都不读：写它的是另一个账号。
func (f *DocsFiles) Status() (domain.DocsStatus, bool, error) {
	info, err := os.Lstat(f.status)
	if errors.Is(err, fs.ErrNotExist) {
		return domain.DocsStatus{}, false, nil
	}
	if err != nil {
		return domain.DocsStatus{}, false, errors.New("docs status: cannot be read")
	}
	if !info.Mode().IsRegular() || info.Size() > maxDocsStatusBytes {
		return domain.DocsStatus{}, false, errors.New("docs status: not a small regular file")
	}
	file, err := os.Open(f.status)
	if err != nil {
		return domain.DocsStatus{}, false, errors.New("docs status: cannot be read")
	}
	defer file.Close()
	if opened, err := file.Stat(); err != nil || !os.SameFile(info, opened) {
		return domain.DocsStatus{}, false, errors.New("docs status: changed while it was opened")
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxDocsStatusBytes))
	if err != nil {
		return domain.DocsStatus{}, false, errors.New("docs status: cannot be read")
	}
	status, err := domain.ParseDocsStatus(raw)
	return status, err == nil, err
}

// replaceFile 换掉整个文件：先写临时文件再改名，读的人看到的总是完整的一份。权限 0640：组由目录的 setgid 定，
// 单元里的 UMask=0077 管不到显式的 Chmod。
func replaceFile(path string, raw []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(raw, '\n'))
	if err == nil {
		err = tmp.Chmod(0o640)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
