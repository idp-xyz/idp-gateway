// Package files 是控制台读写本机文件的适配器：会重读的 JWKS 与名单、审计与改动记录、证书到期。
package files

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsconsole/domain"
)

type signature struct {
	size  int64
	mtime time.Time
	ino   uint64
}

// reloading 是一份「文件变了就重读」的值。每次取值前 Stat 一下，签名（inode、大小、修改时间）变了才读，
// 读不成或解析不过就沿用上一份并记一条日志：JWKS 与名单都在每个请求的路径上，一次写到一半的文件
// 不该让所有人被拒，也不该悄悄换成一份坏的。启动时第一次必须读成。
type reloading[T any] struct {
	path  string
	parse func([]byte) (T, error)
	// strict 在读之前再查一次文件本身（权限）。
	check func(os.FileInfo) error
	log   *slog.Logger
	what  string

	mu    sync.Mutex
	sig   signature
	value T
}

func newReloading[T any](what, path string, parse func([]byte) (T, error), check func(os.FileInfo) error, log *slog.Logger) (*reloading[T], error) {
	r := &reloading[T]{path: path, parse: parse, check: check, log: log, what: what}
	if _, err := r.load(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return r, nil
}

func (r *reloading[T]) load() (T, error) {
	var zero T
	info, err := os.Lstat(r.path)
	if err != nil {
		return zero, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return zero, errors.New("must be a regular file, not a symlink")
	}
	if r.check != nil {
		if err := r.check(info); err != nil {
			return zero, err
		}
	}
	file, err := os.Open(r.path)
	if err != nil {
		return zero, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 4<<20))
	if err != nil {
		return zero, err
	}
	v, err := r.parse(raw)
	if err != nil {
		return zero, err
	}
	r.value, r.sig = v, sigOf(info)
	return v, nil
}

func (r *reloading[T]) get() T {
	r.mu.Lock()
	defer r.mu.Unlock()
	info, err := os.Stat(r.path)
	if err == nil && sigOf(info) == r.sig {
		return r.value
	}
	if _, err := r.load(); err != nil && r.log != nil {
		// 沿用上一份；同一个坏文件每个请求都会走到这里，所以用 Debug 以外的最低级别也只在签名变时才有意义，
		// 这里不再另做去重：写坏的文件很快会被人修好。
		r.log.Warn("console file not reloaded, keeping the previous one", "file", r.what, "error", err.Error())
	}
	return r.value
}

// Keys 是 ports.KeySource。
type Keys struct{ r *reloading[domain.KeySet] }

// OpenKeys 读 JWKS 文件，之后每次取值看一眼文件变没变（sync-jwks 是改名换文件的，inode 会变）。
func OpenKeys(path string, log *slog.Logger) (*Keys, error) {
	r, err := newReloading("jwks", path, domain.ParseKeySet, nil, log)
	if err != nil {
		return nil, err
	}
	return &Keys{r}, nil
}

// Keys 返回此刻有效的密钥集。
func (k *Keys) Keys() domain.KeySet { return k.r.get() }

// RoleFile 是 ports.RoleSource。
type RoleFile struct{ r *reloading[domain.Roles] }

// OpenRoles 读名单。名单决定谁能改，所以文件不许组或其他人可写：谁能写它谁就能给自己提权。
func OpenRoles(path string, log *slog.Logger) (*RoleFile, error) {
	check := func(info os.FileInfo) error {
		if info.Mode().Perm()&0o022 != 0 {
			return errors.New("must not be writable by group or others")
		}
		return nil
	}
	r, err := newReloading("roles", path, domain.ParseRoles, check, log)
	if err != nil {
		return nil, err
	}
	return &RoleFile{r}, nil
}

// Roles 返回此刻有效的名单。
func (f *RoleFile) Roles() domain.Roles { return f.r.get() }
