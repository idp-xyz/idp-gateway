package filestore

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"go.idp.xyz/idp-gateway/internal/ingresslimit/adapters/wire"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/domain"
	"go.idp.xyz/idp-gateway/internal/ingresslimit/ports"
)

const maxBlocksBytes = 1 << 20

// Blocks 是落在文件里的封禁表（ADR-0031 决策 5），做法照出站的撤销表（ADR-0012，egressauthz 的 filestore.Revocations）：
//
//   - 文件是 0600，别人可读就读不成；启动时读不成就不启动。「没有封禁」是写着空列表的文件，不是没有文件：
//     文件丢了不能等于所有封禁都解除了；
//   - 运行中文件被换（大小、修改时间、权限或 inode 变了）就整份重读，读不成沿用上一份，同一份坏文件只记一次；
//   - 收紧（Add）先在内存里生效再落盘：落盘失败时封禁仍然有效，返回 ErrNotPersisted，下一次改动会把它一并写下去，
//     没写下去之前文件的变化不会盖掉内存；
//   - 放宽（Remove）先落盘：写不成就什么也不改；磁盘上的文件读不成时也不放宽；
//   - 写之前占旁边的锁文件，读磁盘上最新的一份再合并，临时文件加刷盘加改名加刷目录。
type Blocks struct {
	path   string
	logger *slog.Logger
	now    func() time.Time

	writing sync.Mutex

	mu        sync.Mutex
	inWrite   bool
	table     *domain.BlockTable
	unwritten bool
	seen      os.FileInfo
	failing   bool // 当前这份坏文件已经记过了
}

// LoadBlocks 读封禁文件，读不成就返回错误，调用方应当不启动。
func LoadBlocks(path string, logger *slog.Logger) (*Blocks, error) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	b := &Blocks{path: path, logger: logger, now: time.Now}
	table, info, err := readBlocks(path)
	if err != nil {
		return nil, err
	}
	b.table, b.seen = table, info
	return b, nil
}

func readBlocks(path string) (*domain.BlockTable, os.FileInfo, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, fmt.Errorf("blocks: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("blocks: %w", err)
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 {
		return nil, info, fmt.Errorf("blocks %s: mode %04o is readable by others; want 0600 or stricter", path, mode)
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxBlocksBytes+1))
	if err != nil {
		return nil, info, fmt.Errorf("blocks: %w", err)
	}
	if len(raw) > maxBlocksBytes {
		return nil, info, fmt.Errorf("blocks %s: file is larger than %d bytes", path, maxBlocksBytes)
	}
	entries, err := wire.ParseBlocks(raw)
	if err != nil {
		return nil, info, fmt.Errorf("blocks %s: %w", path, err)
	}
	table, err := domain.NewBlockTable(entries)
	if err != nil {
		return nil, info, fmt.Errorf("blocks %s: %w", path, err)
	}
	return table, info, nil
}

// Current 实现 ports.Blocks：文件变了就先重读，读不成沿用上一份。
func (b *Blocks) Current() *domain.BlockTable {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refreshLocked()
	return b.table
}

func (b *Blocks) refreshLocked() {
	// 内存里有没落盘的收紧时，文件即使变了也不拿它盖内存；写的时候再把磁盘上多出来的并进来。
	if b.inWrite || b.unwritten {
		return
	}
	info, err := os.Stat(b.path)
	if err != nil {
		if !b.failing {
			b.failing = true
			b.logger.Error("blocks file cannot be seen; still using the last one that loaded", "path", b.path, "error", err.Error())
		}
		return
	}
	if b.seen != nil && sameFile(b.seen, info) {
		return
	}
	table, read, err := readBlocks(b.path)
	if err != nil {
		b.seen = info
		if read != nil {
			b.seen = read
		}
		b.failing = true
		b.logger.Error("blocks file did not load; still using the last one that loaded", "path", b.path, "error", err.Error(), "blocks", b.table.Len())
		return
	}
	b.table, b.seen, b.failing = table, read, false
	b.logger.Info("blocks file loaded again", "path", b.path, "blocks", table.Len())
}

// List 实现 ports.BlockStore：全部表项，含已到期的。
func (b *Blocks) List() []domain.Block { return b.Current().Entries() }

// Add 实现 ports.BlockStore。
func (b *Blocks) Add(entry domain.Block) (domain.Block, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	b.setInWrite(true)
	defer b.setInWrite(false)

	release, err := hold(b.path)
	if err != nil {
		// 连锁文件都占不到，磁盘上的状态不明；收紧仍然要生效，只是没有落盘。
		return b.tightenOnly(entry, err)
	}
	defer release()

	b.mu.Lock()
	base := b.table.Entries()
	unwritten := b.unwritten
	b.mu.Unlock()
	// 磁盘上最新的一份：别人（另一个进程、人手）写的并进来。读不成时用内存里的这份：
	// 写下去的整份会把坏文件换成好的，比留着坏文件、让重启之后一个封禁都没有要好。
	if disk, _, err := readBlocks(b.path); err == nil {
		if unwritten {
			base = unionBlocks(base, disk.Entries())
		} else {
			base = disk.Entries()
		}
	}
	for _, existing := range base {
		if existing.SameTarget(entry) && !existing.Expired(entry.At) {
			return existing, fmt.Errorf("%w: %s", ports.ErrDuplicate, existing.ID)
		}
	}
	next, err := domain.NewBlockTable(append(base, entry))
	if err != nil {
		return domain.Block{}, fmt.Errorf("%w: %v", ports.ErrInvalid, err)
	}
	// 收紧先生效：下一个请求就看得到，落盘在后面。
	b.mu.Lock()
	b.table, b.unwritten = next, true
	b.mu.Unlock()

	if err := b.persist(next); err != nil {
		b.logger.Error("block is in effect but did not reach the disk", "block", entry.ID, "error", err.Error())
		return entry, fmt.Errorf("%w: %v", ports.ErrNotPersisted, err)
	}
	return entry, nil
}

func (b *Blocks) tightenOnly(entry domain.Block, cause error) (domain.Block, error) {
	b.mu.Lock()
	base := b.table.Entries()
	b.mu.Unlock()
	for _, existing := range base {
		if existing.SameTarget(entry) && !existing.Expired(entry.At) {
			return existing, fmt.Errorf("%w: %s", ports.ErrDuplicate, existing.ID)
		}
	}
	next, err := domain.NewBlockTable(append(base, entry))
	if err != nil {
		return domain.Block{}, fmt.Errorf("%w: %v", ports.ErrInvalid, err)
	}
	b.mu.Lock()
	b.table, b.unwritten = next, true
	b.mu.Unlock()
	return entry, fmt.Errorf("%w: %v", ports.ErrNotPersisted, cause)
}

// Remove 实现 ports.BlockStore。
func (b *Blocks) Remove(id string) (domain.Block, error) {
	b.writing.Lock()
	defer b.writing.Unlock()
	b.setInWrite(true)
	defer b.setInWrite(false)

	release, err := hold(b.path)
	if err != nil {
		return domain.Block{}, fmt.Errorf("%w: %v", ports.ErrNotWritten, err)
	}
	defer release()

	disk, _, err := readBlocks(b.path)
	if err != nil {
		return domain.Block{}, fmt.Errorf("%w: %v", ports.ErrUnreadable, err)
	}
	base := disk.Entries()
	b.mu.Lock()
	if b.unwritten {
		base = unionBlocks(b.table.Entries(), base)
	}
	b.mu.Unlock()
	var removed domain.Block
	kept := make([]domain.Block, 0, len(base))
	found := false
	for _, entry := range base {
		if entry.ID == id {
			removed, found = entry, true
			continue
		}
		kept = append(kept, entry)
	}
	if !found {
		return domain.Block{}, fmt.Errorf("block %q: %w", id, ports.ErrNotFound)
	}
	next, err := domain.NewBlockTable(kept)
	if err != nil {
		return domain.Block{}, fmt.Errorf("%w: %v", ports.ErrInvalid, err)
	}
	// 放宽先落盘：写不成，内存也不放。
	if err := b.write(next); err != nil {
		return domain.Block{}, fmt.Errorf("%w: %v", ports.ErrNotWritten, err)
	}
	b.mu.Lock()
	b.table, b.unwritten = next, false
	b.mu.Unlock()
	b.settle()
	return removed, nil
}

// persist 把 table 写到文件，成功就记下这份文件、不再算「没落盘」。
func (b *Blocks) persist(table *domain.BlockTable) error {
	if err := b.write(table); err != nil {
		return err
	}
	b.mu.Lock()
	b.unwritten = false
	b.mu.Unlock()
	b.settle()
	return nil
}

func (b *Blocks) settle() {
	info, err := os.Stat(b.path)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failing = false
	if err == nil {
		b.seen = info
	} else {
		b.seen = nil
	}
}

func (b *Blocks) write(table *domain.BlockTable) error {
	encoded, err := wire.MarshalBlocks(table.Entries())
	if err != nil {
		return err
	}
	return writeAtomic(b.path, encoded, 0o600)
}

func (b *Blocks) setInWrite(on bool) {
	b.mu.Lock()
	b.inWrite = on
	b.mu.Unlock()
}

// unionBlocks 保留 local 里已有的项，再补上 disk 里 id 不同的。
func unionBlocks(local, disk []domain.Block) []domain.Block {
	seen := make(map[string]struct{}, len(local))
	merged := append([]domain.Block(nil), local...)
	for _, entry := range local {
		seen[entry.ID] = struct{}{}
	}
	for _, entry := range disk {
		if _, ok := seen[entry.ID]; !ok {
			merged = append(merged, entry)
		}
	}
	return merged
}
