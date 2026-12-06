package projects

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"github.com/et8x8/melon/internal/saferead"
)

// Entry は要約インデックスの 1 プロジェクト分（.state/projects-index/<キー>.json）。
type Entry struct {
	RepoID       string `json:"repo_id"`
	DisplayName  string `json:"display_name"`
	CanonicalKey string `json:"canonical_key"`
	Path         string `json:"path"`
	Summary      string `json:"summary"`
	// UpdatedAt は要約を更新した時刻（RFC3339）。要約が未作成なら空。
	UpdatedAt string `json:"updated_at"`
	// IndexedHead は要約した時点の HEAD のコミット SHA（取得できなかったときは空）。
	IndexedHead  string `json:"indexed_head"`
	NeedsRefresh bool   `json:"needs_refresh"`
	// RefreshSeq はエントリの版。更新の印を付けたとき・要約を保存したときに 1 進める。
	// 要約の作成を始めた後に、新しい印が付いたり別の要約が保存されたりしていないかを、保存時に確かめるために使う。
	RefreshSeq int `json:"refresh_seq"`
}

// 鮮度の判定理由（stale_reason）。
const (
	ReasonMissing      = "missing"
	ReasonUnreadable   = "unreadable"
	ReasonNeedsRefresh = "needs_refresh"
	ReasonTTLExpired   = "ttl_expired"
	ReasonHeadChanged  = "head_changed"
)

// MaxSummaryBytes は要約の上限。
const MaxSummaryBytes = 64 * 1024

// maxEntryBytes はインデックスのファイル 1 つの上限（書き込み・読み取りで共通）。
// JSON では 1 バイトが最大 6 バイト（\u00XX）になるため、要約の上限の 6 倍に他の項目の分を足す。
const maxEntryBytes = 6*MaxSummaryBytes + 64*1024

// IndexDir は要約インデックスのディレクトリ。
func IndexDir(root string) string { return filepath.Join(root, ".state", "projects-index") }

var plainKeyRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// FileName はリポジトリ ID からインデックスのファイル名を作る（ID がそのまま使えない文字を含むなら sha256 で置き換える）。
func FileName(repoID string) string {
	if plainKeyRE.MatchString(repoID) {
		return repoID + ".json"
	}
	s := sha256.Sum256([]byte(repoID))
	return "sha256-" + hex.EncodeToString(s[:]) + ".json"
}

// ensureDir はインデックスのディレクトリを作り、.state と合わせてシンボリックリンクでない実ディレクトリであることを確かめる。
func ensureDir(root string) (string, error) {
	dir := IndexDir(root)
	// リンクをたどって別の場所に作らないよう、1 段ずつ作ってから実ディレクトリであることを確かめる
	for _, d := range []string{filepath.Dir(dir), dir} {
		if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		if !saferead.IsRealDir(d) {
			return "", fmt.Errorf("%s がシンボリックリンクか、ディレクトリではありません", d)
		}
	}
	return dir, nil
}

// lock はインデックス全体の排他ロックを取る（実行の完了時の印付けと yesand projects update の競合を防ぐ）。
func lock(dir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// errUnreadable は、エントリが存在するが読めない・壊れていること。
var errUnreadable = errors.New("要約インデックスのエントリを読めません")

func readEntry(dir, repoID string) (*Entry, error) {
	if !saferead.IsRealDir(dir) {
		return nil, nil
	}
	b, err := saferead.ReadBytes(dir, FileName(repoID), maxEntryBytes, "")
	if err != nil {
		if saferead.ReasonOf(err) == saferead.Missing {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: %v", errUnreadable, err)
	}
	var e Entry
	if err := json.Unmarshal(b, &e); err != nil || e.RepoID != repoID {
		return nil, fmt.Errorf("%w: %s", errUnreadable, FileName(repoID))
	}
	return &e, nil
}

func writeEntry(dir string, e *Entry) error {
	b, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return err
	}
	if len(b)+1 > maxEntryBytes {
		return fmt.Errorf("要約インデックスのエントリが %d バイトを超えるため保存できません", maxEntryBytes)
	}
	return saferead.WriteIntoDir(dir, FileName(e.RepoID), append(b, '\n'), 0o600)
}

// LoadEntry はリポジトリの要約インデックスを読む。ない場合は (nil, nil)、壊れている場合はエラー。
func LoadEntry(root, repoID string) (*Entry, error) {
	dir := IndexDir(root)
	if _, err := os.Lstat(filepath.Dir(dir)); err == nil && !saferead.IsRealDir(filepath.Dir(dir)) {
		return nil, fmt.Errorf("%w: %s がシンボリックリンクか、ディレクトリではありません", errUnreadable, filepath.Dir(dir))
	}
	return readEntry(dir, repoID)
}

// withEntry はロックの下でエントリを読み、edit で変更して保存する（edit が false を返したら保存しない）。
func withEntry(root string, r Repo, edit func(e *Entry) bool) (Entry, error) {
	dir, err := ensureDir(root)
	if err != nil {
		return Entry{}, err
	}
	unlock, err := lock(dir)
	if err != nil {
		return Entry{}, err
	}
	defer unlock()
	e, err := readEntry(dir, r.ID)
	if err != nil || e == nil {
		// 壊れたエントリは作り直す（世代は 0 から）
		e = &Entry{RepoID: r.ID}
	}
	cur := *e
	e.DisplayName, e.CanonicalKey, e.Path = r.DisplayName, r.CanonicalKey, r.Path
	if !edit(e) {
		return cur, nil
	}
	if err := writeEntry(dir, e); err != nil {
		return Entry{}, err
	}
	return *e, nil
}

// Token は要約の作成を始める時点の状態（エントリの版と HEAD）。yesand projects list の refresh_token。
type Token struct {
	Seq  int
	Head string
}

// String は "<世代>:<HEAD>" の形にする。
func (t Token) String() string { return fmt.Sprintf("%d:%s", t.Seq, t.Head) }

var tokenRE = regexp.MustCompile(`^(0|[1-9][0-9]{0,9}):([0-9a-f]{40}|[0-9a-f]{64})?$`)

// ParseToken は "<世代>:<HEAD>" を読む。
func ParseToken(s string) (Token, error) {
	m := tokenRE.FindStringSubmatch(s)
	if m == nil {
		return Token{}, fmt.Errorf("refresh_token %q の形式が不正です（yesand projects list --json の refresh_token をそのまま指定してください）", s)
	}
	var seq int
	fmt.Sscan(m[1], &seq)
	return Token{Seq: seq, Head: m[2]}, nil
}

// CurrentToken は、いま要約の作成を始める場合のトークン（現在の版と、現在の HEAD）を返す。
func CurrentToken(e *Entry, head string) Token {
	t := Token{Head: head}
	if e != nil {
		t.Seq = e.RefreshSeq
	}
	return t
}

// 要約を保存しなかった理由。
const (
	// RejectSeq は、要約の作成を始めた後に、新しい更新の印が付いたか別の要約が保存されたこと。
	RejectSeq = "seq_changed"
	// RejectHead は、要約の元にした HEAD が対象リポジトリの現在の HEAD と違うこと。
	RejectHead = "head_changed"
)

// UpdateSummary は要約を保存し、更新時刻と、要約の元にした HEAD を記録して、更新の印を消し、版を進める。
// 対象リポジトリの現在の HEAD は、インデックスのロックを取った後に head() で読む（ロック待ちの間に HEAD が進んでも拒否できるようにする）。
// since が nil なら、ロックの下で読んだ現在の版と HEAD の要約として保存する。
// since があるときは、版が since.Seq と違うとき、または since.Head と現在の HEAD がともに分かっていて異なるときは、
// 何も変えずに理由（RejectSeq / RejectHead）を返す。保存したら空文字。
func UpdateSummary(root string, r Repo, summary string, since *Token, head func() string, now time.Time) (e Entry, rejected string, err error) {
	e, err = withEntry(root, r, func(e *Entry) bool {
		current := head()
		t := Token{Seq: e.RefreshSeq, Head: current}
		if since != nil {
			t = *since
		}
		if e.RefreshSeq != t.Seq {
			rejected = RejectSeq
			return false
		}
		if t.Head != "" && current != "" && t.Head != current {
			rejected = RejectHead
			return false
		}
		e.Summary = summary
		e.UpdatedAt = now.UTC().Format(time.RFC3339)
		e.IndexedHead = t.Head
		e.NeedsRefresh = false
		e.RefreshSeq++
		return true
	})
	return e, rejected, err
}

// MarkNeedsRefresh は要約の更新が必要という印を付け、版を進める（要約・更新時刻・HEAD は変えない。エントリがなければ要約なしで作る）。
func MarkNeedsRefresh(root string, r Repo) error {
	_, err := withEntry(root, r, func(e *Entry) bool {
		e.NeedsRefresh = true
		e.RefreshSeq++
		return true
	})
	return err
}

// Staleness は要約の鮮度を判定し、更新が必要なら理由を返す（必要なければ空文字）。
// 理由は、未作成（missing）・読めない（unreadable）→ 印付き（needs_refresh）→ 期限切れ（ttl_expired）→
// HEAD の変化（head_changed）の順で最初に当てはまったもの。currentHead が空なら HEAD は比べない。
func Staleness(e *Entry, loadErr error, ttl time.Duration, currentHead string, now time.Time) string {
	if loadErr != nil {
		return ReasonUnreadable
	}
	if e == nil || e.Summary == "" {
		return ReasonMissing
	}
	if e.NeedsRefresh {
		return ReasonNeedsRefresh
	}
	t, err := time.Parse(time.RFC3339, e.UpdatedAt)
	if err != nil || now.Sub(t) > ttl {
		return ReasonTTLExpired
	}
	if currentHead != "" && e.IndexedHead != "" && currentHead != e.IndexedHead {
		return ReasonHeadChanged
	}
	return ""
}
