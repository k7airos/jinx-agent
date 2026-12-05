package memory

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/k7airos/jinx-agent/internal/config"
)

const (
	defaultFileWindowDays    = 7
	defaultFileMaxItems      = 8
	defaultFileMaxRunes      = 2400
	defaultFileRecallTimeout = 500 * time.Millisecond
	maxMemoryFileBytes       = 64 << 10
)

var (
	dailyMemoryFilePattern   = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})\.md$`)
	weeklyArchiveFilePattern = regexp.MustCompile(`^weekly-(\d{4}-W\d{2})\.md$`)
	bulletKindPrefixPattern  = regexp.MustCompile(`^\[([A-Za-z][A-Za-z0-9_-]{0,31})\]\s+`)
)

// FileProvider reads bounded daily and weekly Markdown memory files produced
// out-of-band (e.g. by jinx-memory-summarizer) with zero resident model or DB.
type FileProvider struct {
	rootDir       string
	windowDays    int
	maxItems      int
	maxRunes      int
	recallTimeout time.Duration
}

// NewFileProvider constructs a read-only file-backed memory Provider.
func NewFileProvider(cfg config.MemoryConfig) (*FileProvider, error) {
	dir := strings.TrimSpace(cfg.File.Dir)
	if dir == "" || !filepath.IsAbs(dir) || strings.ContainsRune(dir, 0) {
		return nil, errors.New("file memory dir must be a non-empty absolute path")
	}
	windowDays := cfg.File.WindowDays
	if windowDays <= 0 {
		windowDays = defaultFileWindowDays
	}
	maxItems := cfg.File.MaxItems
	if maxItems <= 0 {
		maxItems = defaultFileMaxItems
	}
	maxRunes := cfg.File.MaxRunes
	if maxRunes <= 0 {
		maxRunes = defaultFileMaxRunes
	}
	recallTimeout := time.Duration(cfg.RecallTimeoutMs) * time.Millisecond
	if recallTimeout <= 0 {
		recallTimeout = defaultFileRecallTimeout
	}
	return &FileProvider{
		rootDir:       filepath.Clean(dir),
		windowDays:    windowDays,
		maxItems:      maxItems,
		maxRunes:      maxRunes,
		recallTimeout: recallTimeout,
	}, nil
}

func (p *FileProvider) Name() string  { return "file" }
func (p *FileProvider) Enabled() bool { return true }

// SanitizeProfileSuffix converts a container ID into a safe directory suffix,
// matching jinx/internal/contracts.SanitizeProfileSuffix byte-for-byte for all
// valid container IDs while preventing path traversal on untrusted input.
func SanitizeProfileSuffix(id string) string {
	if strings.HasSuffix(id, "@chatroom") {
		prefix := strings.TrimSuffix(id, "@chatroom")
		if prefix != "" && isSafeProfileSuffix(prefix) {
			return prefix
		}
		id = prefix
	}
	var out strings.Builder
	out.Grow(len(id))
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			out.WriteRune(r)
		} else {
			out.WriteByte('-')
		}
	}
	if out.Len() == 0 {
		return "container"
	}
	return out.String()
}

func isSafeProfileSuffix(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func (p *FileProvider) Health(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return checkReadableNonSymlinkDir(p.rootDir)
}

func (p *FileProvider) RetainAsync(RetainRequest) error {
	// File memory is written out-of-band by the scheduled summarizer plugin.
	return nil
}

func (p *FileProvider) Close() error { return nil }

type fileMemoryEntry struct {
	item      MemoryItem
	runes     int
	origIdx   int
	isArchive bool
}

func (p *FileProvider) Recall(ctx context.Context, req RecallRequest) ([]MemoryItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bankID := strings.TrimSpace(req.BankID)
	if bankID == "" {
		return nil, nil
	}

	recallCtx, cancel := context.WithTimeout(ctx, p.recallTimeout)
	defer cancel()

	if err := checkNonSymlinkDir(p.rootDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	containerDir, err := p.resolveContainerDir(bankID)
	if err != nil {
		return nil, err
	}
	if err := checkNonSymlinkDir(containerDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// Fail-open for new containers without memory files yet.
			return nil, nil
		}
		return nil, err
	}

	layer2Dir := filepath.Join(containerDir, "layer2")
	if err := checkNonSymlinkDir(layer2Dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	maxItems := req.MaxItems
	if maxItems <= 0 || maxItems > p.maxItems {
		maxItems = p.maxItems
	}
	maxRunes := req.MaxChars
	if maxRunes <= 0 || maxRunes > p.maxRunes {
		maxRunes = p.maxRunes
	}

	var entries []fileMemoryEntry

	// 1. Load newest-first active daily files (up to windowDays).
	dailyDir := filepath.Join(layer2Dir, "daily")
	if err := recallCtx.Err(); err != nil {
		return nil, err
	}
	if err := checkNonSymlinkDir(dailyDir); err == nil {
		dailyEntries, err := p.loadDailyEntries(recallCtx, dailyDir)
		if err != nil {
			return nil, err
		}
		entries = append(entries, dailyEntries...)
	}

	// 2. Load latest weekly archive file if present.
	archiveDir := filepath.Join(layer2Dir, "archive")
	if err := recallCtx.Err(); err != nil {
		return nil, err
	}
	if err := checkNonSymlinkDir(archiveDir); err == nil {
		archiveEntries, err := p.loadLatestArchiveEntries(recallCtx, archiveDir)
		if err != nil {
			return nil, err
		}
		entries = append(entries, archiveEntries...)
	}

	if len(entries) == 0 {
		return nil, nil
	}
	for i := range entries {
		entries[i].origIdx = i
	}

	return selectEntries(entries, req.Query, maxItems, maxRunes), nil
}

func (p *FileProvider) resolveContainerDir(bankID string) (string, error) {
	suffix := SanitizeProfileSuffix(bankID)
	if !isSafeProfileSuffix(suffix) {
		return "", errors.New("invalid container id")
	}
	candidate := filepath.Join(p.rootDir, suffix)
	if filepath.Dir(candidate) != p.rootDir {
		return "", errors.New("container path escapes root directory")
	}
	rel, err := filepath.Rel(p.rootDir, candidate)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "..") || strings.ContainsRune(rel, filepath.Separator) {
		return "", errors.New("container path escapes root directory")
	}
	return candidate, nil
}

func (p *FileProvider) loadDailyEntries(ctx context.Context, dailyDir string) ([]fileMemoryEntry, error) {
	dirEntries, err := os.ReadDir(dailyDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	type dailyFile struct {
		name string
		date string
	}
	var files []dailyFile
	for _, de := range dirEntries {
		name := de.Name()
		m := dailyMemoryFilePattern.FindStringSubmatch(name)
		if len(m) != 2 {
			continue
		}
		if _, err := time.Parse("2006-01-02", m[1]); err != nil {
			continue
		}
		files = append(files, dailyFile{name: name, date: m[1]})
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].name > files[j].name
	})

	var out []fileMemoryEntry
	loadedFiles := 0
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if loadedFiles >= p.windowDays {
			break
		}
		data, err := readSafeMemoryFile(filepath.Join(dailyDir, f.name))
		if err != nil {
			continue
		}
		parsed := parseMarkdownBullets(string(data), f.name, f.date, false)
		if len(parsed) == 0 {
			continue
		}
		out = append(out, parsed...)
		loadedFiles++
	}
	return out, nil
}

func (p *FileProvider) loadLatestArchiveEntries(ctx context.Context, archiveDir string) ([]fileMemoryEntry, error) {
	dirEntries, err := os.ReadDir(archiveDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	type archiveFile struct {
		name string
		week string
	}
	var files []archiveFile
	for _, de := range dirEntries {
		name := de.Name()
		m := weeklyArchiveFilePattern.FindStringSubmatch(name)
		if len(m) != 2 {
			continue
		}
		files = append(files, archiveFile{name: name, week: m[1]})
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].name > files[j].name
	})

	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data, err := readSafeMemoryFile(filepath.Join(archiveDir, f.name))
		if err != nil {
			continue
		}
		parsed := parseMarkdownBullets(string(data), f.name, f.week, true)
		if len(parsed) == 0 {
			continue
		}
		return parsed, nil
	}
	return nil, nil
}

func parseMarkdownBullets(raw, fileName, period string, isArchive bool) []fileMemoryEntry {
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	var out []fileMemoryEntry
	idx := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		var body string
		switch {
		case strings.HasPrefix(trimmed, "- "):
			body = strings.TrimSpace(trimmed[2:])
		case strings.HasPrefix(trimmed, "* "):
			body = strings.TrimSpace(trimmed[2:])
		default:
			continue
		}
		if body == "" {
			continue
		}
		idx++

		kind := "daily"
		if isArchive {
			kind = "archive"
		}
		if m := bulletKindPrefixPattern.FindStringSubmatch(body); len(m) == 2 {
			kind = strings.ToLower(m[1])
		}

		prefix := "[" + period + "]"
		if isArchive {
			prefix = "[weekly-" + period + "]"
		}
		content := body
		if !strings.HasPrefix(body, prefix) {
			content = prefix + " " + body
		}

		out = append(out, fileMemoryEntry{
			item: MemoryItem{
				ID:        fmt.Sprintf("%s#%d", fileName, idx),
				Content:   content,
				Kind:      kind,
				Source:    "file",
				Tags:      []string{"source:file_memory", "file:" + fileName},
				Timestamp: period,
			},
			runes:     utf8.RuneCountInString(content),
			isArchive: isArchive,
		})
	}
	return out
}

func selectEntries(entries []fileMemoryEntry, query string, maxItems, maxRunes int) []MemoryItem {
	if len(entries) == 0 || maxItems <= 0 || maxRunes <= 0 {
		return nil
	}

	// Fast path: all entries fit within both item and rune budgets.
	totalRunes := 0
	for _, e := range entries {
		totalRunes += e.runes
	}
	if len(entries) <= maxItems && totalRunes <= maxRunes {
		out := make([]MemoryItem, len(entries))
		for i, e := range entries {
			out[i] = e.item
		}
		return out
	}

	queryTokens := tokenSet(query)

	// Guarantee newest entries while leaving room for query-matched older entries.
	guaranteedCount := 0
	if maxItems >= 2 {
		guaranteedCount = min(2, maxItems/2)
	} else if maxItems == 1 && len(queryTokens) == 0 {
		guaranteedCount = 1
	}

	selected := make([]fileMemoryEntry, 0, min(maxItems, len(entries)))
	picked := make([]bool, len(entries))
	usedRunes := 0

	for i := 0; i < len(entries) && len(selected) < guaranteedCount; i++ {
		if entries[i].runes > maxRunes-usedRunes {
			continue
		}
		selected = append(selected, entries[i])
		picked[i] = true
		usedRunes += entries[i].runes
	}

	// Build IDF table over all candidate entries for lightweight lexical ranking.
	type scoredEntry struct {
		idx   int
		score float64
	}
	remaining := make([]scoredEntry, 0, len(entries)-len(selected))
	if len(queryTokens) > 0 {
		entryTokens := make([]map[string]bool, len(entries))
		df := make(map[string]int, len(entries)*4)
		for i, e := range entries {
			entryTokens[i] = tokenSet(e.item.Content)
			for t := range entryTokens[i] {
				df[t]++
			}
		}
		n := float64(len(entries))
		for i := range entries {
			if picked[i] {
				continue
			}
			score := 0.0
			for t := range queryTokens {
				if entryTokens[i][t] {
					score += math.Log(1 + n/float64(df[t]))
				}
			}
			remaining = append(remaining, scoredEntry{idx: i, score: score})
		}
		sort.SliceStable(remaining, func(a, b int) bool {
			return remaining[a].score > remaining[b].score
		})
	} else {
		for i := range entries {
			if !picked[i] {
				remaining = append(remaining, scoredEntry{idx: i})
			}
		}
	}

	for _, cand := range remaining {
		if len(selected) >= maxItems {
			break
		}
		e := entries[cand.idx]
		if e.runes > maxRunes-usedRunes {
			continue
		}
		selected = append(selected, e)
		usedRunes += e.runes
	}

	// Present selected entries in newest-first order.
	sort.Slice(selected, func(i, j int) bool {
		return selected[i].origIdx < selected[j].origIdx
	})
	out := make([]MemoryItem, len(selected))
	for i, e := range selected {
		out[i] = e.item
	}
	return out
}

func checkNonSymlinkDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("symlink directory rejected")
	}
	if !info.IsDir() {
		return errors.New("path is not a directory")
	}
	return nil
}

func checkReadableNonSymlinkDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("symlink directory rejected")
	}
	if !info.IsDir() {
		return errors.New("path is not a directory")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.IsDir() {
		return errors.New("directory changed during open")
	}
	if _, err := f.Readdirnames(1); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func readSafeMemoryFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, os.ErrPermission
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() || opened.Mode().Perm()&0o077 != 0 {
		return nil, os.ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(f, maxMemoryFileBytes+1))
	if err != nil || len(data) > maxMemoryFileBytes {
		return nil, os.ErrInvalid
	}
	return data, nil
}

var stopASCII = map[string]bool{
	"the": true, "and": true, "for": true, "you": true, "are": true,
	"this": true, "that": true, "with": true, "have": true, "from": true,
	"not": true, "but": true, "can": true, "was": true,
}

var stopHan = map[string]bool{
	"我们": true, "你们": true, "他们": true, "什么": true, "怎么": true, "可以": true, "这个": true, "那个": true, "没有": true,
	"不是": true, "就是": true, "还是": true, "一个": true, "但是": true, "因为": true, "所以": true, "如果": true, "已经": true,
	"现在": true, "知道": true, "觉得": true, "应该": true, "可能": true, "时候": true, "今天": true, "大家": true, "哈哈": true,
	"不用": true, "为啥": true, "是不": true, "有没": true, "一下": true, "感觉": true, "看看": true, "东西": true,
}

// tokenSet splits text into lowercase ASCII words (3+ chars) and Han bigrams,
// matching jinx/internal/dispatcher/history.go for lightweight lexical matching.
func tokenSet(text string) map[string]bool {
	out := map[string]bool{}
	var word, han []rune
	flushWord := func() {
		w := strings.Trim(string(word), ".-_")
		word = word[:0]
		if len(w) >= 3 && !stopASCII[w] {
			out[w] = true
		}
	}
	flushHan := func() {
		for i := 0; i+1 < len(han); i++ {
			if bg := string(han[i : i+2]); !stopHan[bg] {
				out[bg] = true
			}
		}
		han = han[:0]
	}
	for _, r := range strings.ToLower(text) {
		switch {
		case unicode.Is(unicode.Han, r):
			flushWord()
			han = append(han, r)
		case r <= unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '_' || r == '-'):
			flushHan()
			word = append(word, r)
		default:
			flushWord()
			flushHan()
		}
	}
	flushWord()
	flushHan()
	return out
}
