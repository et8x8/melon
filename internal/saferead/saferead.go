// Package saferead は、ワーカーが書き込める場所にあるファイルを、ランタイムが安全に読む。
//
//   - シンボリックリンクをたどらずに開き（O_NOFOLLOW）、FIFO などで止まらないよう O_NONBLOCK で開く
//   - 開いたファイル記述子で種類とサイズを確かめてから、上限付きで読む（検査と読み込みの間のすり替えを防ぐ）
//   - ディレクトリ自体のすり替えに備え、読む前にディレクトリの実パスが想定どおりかを確かめる
package saferead

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// Reason は読めなかった理由。
type Reason string

// 読めなかった理由。
const (
	Missing    Reason = "missing"
	NotRegular Reason = "not_regular"
	TooLarge   Reason = "too_large"
	DirMoved   Reason = "dir_moved"
)

// Error は読めなかったことを表す。
type Error struct{ Reason Reason }

func (e *Error) Error() string { return string(e.Reason) }

// ReasonOf は err の読めなかった理由を返す（Error でなければ not_regular）。
func ReasonOf(err error) Reason {
	var e *Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return NotRegular
}

// Describe は読めなかった理由を文にする。
func Describe(name string, err error) string {
	switch ReasonOf(err) {
	case Missing:
		return name + " がありません"
	case TooLarge:
		return name + " が大きすぎます"
	case DirMoved:
		return name + " のディレクトリがすり替えられています"
	}
	return name + " が通常のファイルではありません（シンボリックリンクなど）"
}

// OpenNoFollow はシンボリックリンクをたどらず、ブロックせずに開く。
func OpenNoFollow(p string) (*os.File, error) {
	fd, err := syscall.Open(p, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return nil, &Error{Reason: Missing}
		}
		return nil, &Error{Reason: NotRegular}
	}
	return os.NewFile(uintptr(fd), p), nil
}

// RealDir は実パスを返す（存在しなければ空）。
func RealDir(dir string) string {
	r, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return ""
	}
	abs, err := filepath.Abs(r)
	if err != nil {
		return ""
	}
	return abs
}

// ReadBytes は dir/name を上限付きで読む。expectedRealDir が空でなければ、dir の実パスがそれと一致しないと読まない。
func ReadBytes(dir, name string, maxBytes int64, expectedRealDir string) ([]byte, error) {
	if expectedRealDir != "" {
		real := RealDir(dir)
		if real == "" {
			return nil, &Error{Reason: Missing}
		}
		if real != expectedRealDir {
			return nil, &Error{Reason: DirMoved}
		}
	}
	f, err := OpenNoFollow(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, &Error{Reason: NotRegular}
	}
	if st.Size() > maxBytes {
		return nil, &Error{Reason: TooLarge}
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, &Error{Reason: NotRegular}
	}
	if int64(len(data)) > maxBytes {
		return nil, &Error{Reason: TooLarge}
	}
	return data, nil
}

// ReadFile は ReadBytes の文字列版。
func ReadFile(dir, name string, maxBytes int64, expectedRealDir string) (string, error) {
	b, err := ReadBytes(dir, name, maxBytes, expectedRealDir)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// ReadTail は dir/name の末尾 maxBytes を読む（先頭が途中の行になることがある）。
func ReadTail(dir, name string, maxBytes int64) (string, error) {
	f, err := OpenNoFollow(filepath.Join(dir, name))
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return "", &Error{Reason: NotRegular}
	}
	n := st.Size()
	if n > maxBytes {
		n = maxBytes
	}
	buf := make([]byte, n)
	read, err := f.ReadAt(buf, st.Size()-n)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", &Error{Reason: NotRegular}
	}
	return string(buf[:read]), nil
}

// IsPlainName はディレクトリ直下のファイル名として使える名前か（区切り文字や . / .. を含まない）。
func IsPlainName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	for _, c := range name {
		if c == '/' || c == '\\' || c == 0 {
			return false
		}
	}
	return true
}

// WriteIntoDir は、ワーカーが書き込めるディレクトリの直下に、ランタイムがファイルを作る。
// 一時ファイルを排他作成（リンクをたどらない）で書いてから rename で置き換えるため、
// 既存のファイルがワーカーの置いたシンボリックリンクでも、リンク先には書き込まない。
func WriteIntoDir(dir, name string, data []byte, mode os.FileMode) error {
	if !IsPlainName(name) {
		return errors.New(name + " はディレクトリ直下のファイル名ではありません")
	}
	tmp := filepath.Join(dir, "."+name+"."+randSuffix()+".tmp")
	fd, err := syscall.Open(tmp, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, uint32(mode))
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), tmp)
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, name))
}

// RemoveEntry はファイル（またはシンボリックリンク）を 1 つ消す。ディレクトリはたどらずに残す。
func RemoveEntry(p string) {
	st, err := os.Lstat(p)
	if err != nil || st.IsDir() {
		return
	}
	_ = os.Remove(p)
}

// IsRealDir は p がシンボリックリンクでない実ディレクトリか。
func IsRealDir(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.IsDir()
}

func randSuffix() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "tmp"
	}
	return hex.EncodeToString(b)
}
