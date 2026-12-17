// Package filescan looks at every file a person uploads before it is stored or
// processed. The built-in checks are cheap and always on (type against
// content, executables and scripts, archive bombs, macros when an orbit
// forbids them); ClamAV over clamd's TCP protocol is optional.
package filescan

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"mercury/internal/identity"
	"mercury/internal/store"
)

// Rules name why a file was refused. The console turns them into words in the
// reader's language; Rejected.Reason is the English text.
const (
	RuleTooLarge         = "too_large"
	RuleBadName          = "bad_name"
	RuleExecutable       = "executable"
	RuleScript           = "script"
	RuleTypeMismatch     = "type_mismatch"
	RuleArchiveBomb      = "archive_bomb"
	RuleArchiveEntries   = "archive_entries"
	RuleArchiveNested    = "archive_nested"
	RuleArchiveInvalid   = "archive_invalid"
	RuleArchiveEncrypted = "archive_encrypted"
	RuleArchivePath      = "archive_path"
	RuleMacros           = "macros"
	RuleMalware          = "malware"
	RuleAVUnavailable    = "av_unavailable"
	RuleScanFailed       = "scan_failed"
)

// Rejected is a file the scan refused.
type Rejected struct {
	Rule   string
	Reason string
}

func (e *Rejected) Error() string { return "file rejected: " + e.Reason }

// FileRejected marks the error for packages that do not import this one.
func (e *Rejected) FileRejected() {}

func reject(rule, reason string) *Rejected { return &Rejected{Rule: rule, Reason: reason} }

// Profile says what kind of file to expect.
type Profile int

const (
	ProfileDocument Profile = iota // a document a person uploads: anything but code
	ProfilePlugin                  // a WebAssembly module
)

// Fail modes: what happens when the antivirus cannot answer.
const (
	FailOpen   = "open"
	FailClosed = "closed"
)

// Settings are an orbit's choices.
type Settings struct {
	BlockMacros bool   `json:"block_macros"`
	ClamAV      bool   `json:"clamav"`
	FailMode    string `json:"fail_mode"`
}

// DefaultSettings apply to an orbit that never changed anything.
var DefaultSettings = Settings{ClamAV: true, FailMode: FailOpen}

// Options configure the service.
type Options struct {
	// ClamAddr is clamd's TCP address ("host:3310"); empty turns the antivirus off.
	ClamAddr    string
	ClamTimeout time.Duration
	Dial        func(ctx context.Context, network, addr string) (net.Conn, error) // tests
	Log         *slog.Logger
	Now         func() time.Time
}

// Service scans files.
type Service struct {
	db   *store.DB
	ids  *identity.Service
	opt  Options
	clam *clam

	mu     sync.Mutex
	status cachedStatus
}

type cachedStatus struct {
	st  ClamStatus
	exp time.Time
}

// New builds the service.
func New(db *store.DB, ids *identity.Service, opt Options) *Service {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Log == nil {
		opt.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Service{db: db, ids: ids, opt: opt, clam: newClam(opt.ClamAddr, opt.ClamTimeout, opt.Dial)}
}

// Input is one file to check.
type Input struct {
	OrbitID string
	ActorID string
	Name    string // as the person named it
	Source  string // where it came from: library, qa_import, plugin, source
	Size    int64
	R       io.ReaderAt
	Profile Profile
	// MaxSize refuses larger files; 0 means no limit here.
	MaxSize int64
}

// Check runs every rule. It returns nil for a clean file and a *Rejected for a
// refused one (which it also records for the orbit's list of blocked files).
// Any other error is a failure of the scan itself, not a verdict.
func (s *Service) Check(ctx context.Context, in Input) error {
	set, err := s.settings(ctx, in.OrbitID)
	if err != nil {
		return err
	}
	rej := s.builtin(ctx, in, set)
	if rej == nil {
		rej = s.antivirus(ctx, in, set)
	}
	if rej == nil {
		return nil
	}
	s.record(ctx, in, rej)
	return rej
}

func (s *Service) builtin(ctx context.Context, in Input, set Settings) *Rejected {
	if in.MaxSize > 0 && in.Size > in.MaxSize {
		return reject(RuleTooLarge, "the file is larger than the limit")
	}
	name := strings.ReplaceAll(in.Name, `\`, "/")
	name = name[strings.LastIndexByte(name, '/')+1:]
	if in.Profile == ProfileDocument && (strings.TrimSpace(name) == "" || suspiciousName(name)) {
		return reject(RuleBadName, "the file name has hidden or control characters")
	}
	ext := cleanExt(name)
	head := readHead(in.R, in.Size)
	got := sniff(head)

	switch got {
	case kExe, kELF, kMachO:
		return reject(RuleExecutable, "the file is a program (executable), not a document")
	case kScript:
		return reject(RuleScript, "the file is a script, not a document")
	}
	if executableExt[ext] {
		return reject(RuleExecutable, "files of this type run code and cannot be uploaded")
	}

	switch in.Profile {
	case ProfilePlugin:
		if got != kWASM {
			return reject(RuleTypeMismatch, "the file is not a WebAssembly module")
		}
		return nil
	}
	if known, ok := kindOK(ext, got); known && !ok {
		return reject(RuleTypeMismatch, "the file is named "+ext+" but its content is "+describe(got))
	}

	switch got {
	case kZIP:
		if rej := checkZip(ctx, in.R, in.Size, ext, set.BlockMacros); rej != nil {
			return rej
		}
	case kGZIP:
		if rej := checkGzip(io.NewSectionReader(in.R, 0, in.Size)); rej != nil {
			return rej
		}
	case kOLE:
		if set.BlockMacros && oleHasMacros(in.R, in.Size) {
			return reject(RuleMacros, "documents with macros are not allowed here")
		}
	}
	return nil
}

func describe(k kind) string {
	switch k {
	case kPDF:
		return "a PDF"
	case kZIP:
		return "a zip archive"
	case kOLE:
		return "an old Office document"
	case kPNG, kJPEG, kGIF, kWEBP, kBMP, kTIFF:
		return "a picture"
	case kGZIP, k7Z, kRAR:
		return "an archive"
	case kRTF:
		return "RTF text"
	case kWASM:
		return "a WebAssembly module"
	case kText:
		return "plain text"
	}
	return "something else"
}

func (s *Service) antivirus(ctx context.Context, in Input, set Settings) *Rejected {
	if s.clam == nil || !set.ClamAV {
		return nil
	}
	virus, err := s.clam.scan(ctx, io.NewSectionReader(in.R, 0, in.Size))
	switch {
	case err == nil && virus == "":
		return nil
	case err == nil:
		return reject(RuleMalware, "the antivirus found a threat: "+virus)
	}
	s.opt.Log.Warn("antivirus scan failed", "err", err, "fail_mode", set.FailMode)
	if set.FailMode == FailClosed {
		return reject(RuleAVUnavailable, "the antivirus did not answer, so the file cannot be accepted")
	}
	return nil
}

// --- settings and the blocked list ---------------------------------------

func (s *Service) settings(ctx context.Context, orbitID string) (Settings, error) {
	set := DefaultSettings
	var macros, av int
	err := s.db.R.QueryRowContext(ctx, `SELECT block_macros, clamav, fail_mode FROM file_scan_settings WHERE orbit_id = ?`, orbitID).Scan(&macros, &av, &set.FailMode)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultSettings, nil
	}
	if err != nil {
		return set, err
	}
	set.BlockMacros, set.ClamAV = macros != 0, av != 0
	return set, nil
}

func (s *Service) admin(ctx context.Context, orbitID, actor string) error {
	role, err := s.ids.Role(ctx, orbitID, actor)
	if err != nil {
		return err
	}
	if role != identity.RoleOwner && role != identity.RoleAdmin {
		return identity.ErrForbidden
	}
	return nil
}

// Settings returns the orbit's settings (admins only).
func (s *Service) Settings(ctx context.Context, orbitID, actor string) (Settings, error) {
	if err := s.admin(ctx, orbitID, actor); err != nil {
		return Settings{}, err
	}
	return s.settings(ctx, orbitID)
}

// SetSettings saves the orbit's settings (admins only).
func (s *Service) SetSettings(ctx context.Context, orbitID, actor string, set Settings) (Settings, error) {
	if err := s.admin(ctx, orbitID, actor); err != nil {
		return Settings{}, err
	}
	if set.FailMode != FailOpen && set.FailMode != FailClosed {
		return Settings{}, &identity.ValidationError{Field: "fail_mode", Reason: "invalid", Message: "fail_mode must be open or closed"}
	}
	b2i := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	now := s.opt.Now().UnixMilli()
	_, err := s.db.W.ExecContext(ctx, `INSERT INTO file_scan_settings(orbit_id, block_macros, clamav, fail_mode, updated_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (orbit_id) DO UPDATE SET block_macros = excluded.block_macros, clamav = excluded.clamav, fail_mode = excluded.fail_mode, updated_at = excluded.updated_at`,
		orbitID, b2i(set.BlockMacros), b2i(set.ClamAV), set.FailMode, now)
	return set, err
}

// Blocked is one refused file.
type Blocked struct {
	ID        string    `json:"id"`
	FileName  string    `json:"file_name"`
	Size      int64     `json:"size"`
	Rule      string    `json:"rule"`
	Reason    string    `json:"reason"`
	Source    string    `json:"source"`
	ActorID   string    `json:"actor_id,omitempty"`
	ActorName string    `json:"actor_name,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

const (
	keepEvents  = 200
	keepFor     = 30 * 24 * time.Hour
	maxNameKept = 200
)

// RecentBlocked lists the newest refused files (admins only).
func (s *Service) RecentBlocked(ctx context.Context, orbitID, actor string, limit int) ([]Blocked, error) {
	if err := s.admin(ctx, orbitID, actor); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, keepEvents)
	rows, err := s.db.R.QueryContext(ctx, `SELECT e.id, e.file_name, e.size, e.rule, e.reason, e.source, e.actor_id, COALESCE(a.name, ''), e.created_at
		FROM file_scan_events e LEFT JOIN accounts a ON a.id = e.actor_id
		WHERE e.orbit_id = ? ORDER BY e.created_at DESC, e.id DESC LIMIT ?`, orbitID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Blocked{}
	for rows.Next() {
		var b Blocked
		var at int64
		if err := rows.Scan(&b.ID, &b.FileName, &b.Size, &b.Rule, &b.Reason, &b.Source, &b.ActorID, &b.ActorName, &at); err != nil {
			return nil, err
		}
		b.CreatedAt = time.UnixMilli(at)
		out = append(out, b)
	}
	return out, rows.Err()
}

// record keeps the refusal and drops old rows. Failing to write is logged and
// never changes the verdict.
func (s *Service) record(ctx context.Context, in Input, rej *Rejected) {
	ctx = context.WithoutCancel(ctx)
	name := in.Name
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	if r := []rune(name); len(r) > maxNameKept {
		name = string(r[:maxNameKept])
	}
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
	now := s.opt.Now()
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO file_scan_events(id, orbit_id, actor_id, file_name, size, rule, reason, source, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			uuid.Must(uuid.NewV7()).String(), in.OrbitID, in.ActorID, name, in.Size, rej.Rule, rej.Reason, in.Source, now.UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM file_scan_events WHERE orbit_id = ? AND created_at < ?`, in.OrbitID, now.Add(-keepFor).UnixMilli()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM file_scan_events WHERE orbit_id = ? AND id NOT IN
			(SELECT id FROM file_scan_events WHERE orbit_id = ? ORDER BY created_at DESC, id DESC LIMIT ?)`, in.OrbitID, in.OrbitID, keepEvents)
		return err
	})
	if err != nil {
		s.opt.Log.Error("file scan: could not record a blocked file", "err", err)
	}
}

// ClamStatus is the antivirus connection, for the settings page.
type ClamStatus struct {
	State   string `json:"state"` // connected | not_configured | error
	Version string `json:"version,omitempty"`
	Error   string `json:"error,omitempty"`
}

// Status pings clamd (at most once in 15 seconds).
func (s *Service) Status(ctx context.Context) ClamStatus {
	if s.clam == nil {
		return ClamStatus{State: "not_configured"}
	}
	s.mu.Lock()
	c := s.status
	s.mu.Unlock()
	if s.opt.Now().Before(c.exp) {
		return c.st
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st := ClamStatus{State: "connected"}
	v, err := s.clam.ping(ctx)
	if err != nil {
		st = ClamStatus{State: "error", Error: "clamd does not answer"}
		s.opt.Log.Warn("clamd status check failed", "err", err)
	} else {
		st.Version = v
	}
	s.mu.Lock()
	s.status = cachedStatus{st: st, exp: s.opt.Now().Add(15 * time.Second)}
	s.mu.Unlock()
	return st
}
