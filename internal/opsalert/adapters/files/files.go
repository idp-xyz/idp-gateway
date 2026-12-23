// Package files 是告警程序读写本机文件的适配器：控制台写的状态文件（只读）、自己的状态、机器人的收信地址。
package files

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"go.idp.xyz/idp-gateway/internal/opsalert/domain"
	"go.idp.xyz/idp-gateway/internal/opsalert/ports"
)

// maxFile 是读一个文件最多读多少：三个文件都很小。
const maxFile = 1 << 20

// Attention 是控制台写的状态文件。
type Attention struct{ Path string }

var _ ports.Source = Attention{}

// Read 每次都重新读：控制台是改名换文件的，读到的总是完整的一份。
func (a Attention) Read() (domain.Report, error) {
	raw, _, err := read(a.Path)
	if err != nil {
		return domain.Report{}, err
	}
	return domain.ParseReport(raw)
}

// State 是告警程序自己的状态文件，0600，写临时文件再改名。
type State struct{ Path string }

var _ ports.Store = State{}

// Load 读上次的状态。文件不存在是一份空的；读不懂也给一份空的，另给错误。
func (s State) Load() (domain.State, error) {
	raw, _, err := read(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return domain.NewState(), nil
	}
	if err != nil {
		return domain.NewState(), err
	}
	var state domain.State
	if err := json.Unmarshal(raw, &state); err != nil || state.V != domain.StateVersion {
		return domain.NewState(), errors.New("the state file is not one this version writes")
	}
	if state.Incidents == nil {
		state.Incidents = map[string]*domain.Incident{}
	}
	for key, inc := range state.Incidents {
		if inc == nil {
			delete(state.Incidents, key)
		}
	}
	return state, nil
}

// Save 换掉状态文件。
func (s State) Save(state domain.State) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.Path), ".state-*.tmp") // CreateTemp 建的就是 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(raw, '\n'))
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.Path)
}

// Secret 读收信地址那个文件的内容。它就是密钥：只许属主写、组最多能读、别人什么都不能。错误里没有内容。
func Secret(path string) (string, error) {
	raw, info, err := read(path)
	if err != nil {
		return "", err
	}
	if info.Mode().Perm()&0o037 != 0 {
		return "", fmt.Errorf("%s must not be open to others (0600 or 0640), it is %04o", path, info.Mode().Perm())
	}
	return string(raw), nil
}

func read(path string) ([]byte, os.FileInfo, error) {
	link, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !link.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s must be a regular file, not a link", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxFile+1))
	if err != nil {
		return nil, nil, err
	}
	if len(raw) > maxFile {
		return nil, nil, fmt.Errorf("%s is larger than 1 MiB", path)
	}
	return raw, info, nil
}

// SystemClock 是此刻，本机时间。
type SystemClock struct{}

var _ ports.Clock = SystemClock{}

// Now 实现 ports.Clock。
func (SystemClock) Now() time.Time { return time.Now() }
