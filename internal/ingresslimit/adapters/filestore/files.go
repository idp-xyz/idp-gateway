package filestore

import (
	"os"
	"path/filepath"
	"syscall"
)

// hold 占住路径旁边的锁文件。数据文件每次写都会改名，锁要落在不会被换掉的那个文件上。
// 占着的进程退出时内核放开。锁文件留着，权限是 0600。
func hold(path string) (func(), error) {
	file, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		_ = file.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
	}, nil
}

// writeAtomic 把整份内容换到 path 上：写临时文件，刷盘，改名，再刷目录。中途失败时原来的文件不动。
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	next := path + ".next"
	file, err := os.OpenFile(next, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	// 上一次留下的临时文件可能是别的权限：O_TRUNC 不改权限。
	err = file.Chmod(mode)
	if err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(next, path)
	}
	if err != nil {
		_ = os.Remove(next)
		return err
	}
	// 改名之后刷目录：不然断电时可能回到改名之前。
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

// sameFile 报告两次 Stat 看到的是不是同一个文件内容：改名换入会换 inode，原地改写会变修改时间或大小。
func sameFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size() && a.Mode().Perm() == b.Mode().Perm()
}
