package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/k7airos/jinx-agent/internal/config"
)

func TestSanitizeProfileSuffixParityAndTraversalSafety(t *testing.T) {
	// Byte-for-byte parity with jinx/internal/contracts.SanitizeProfileSuffix
	cases := []struct {
		in   string
		want string
	}{
		{"123456789@chatroom", "123456789"},
		{"demo_group-01@chatroom", "demo_group-01"},
		{"v2ex:python", "v2ex-python"},
		{"bilibili:BV1xx411c7mD", "bilibili-BV1xx411c7mD"},
		{"web:room.alpha:sub+1", "web-room-alpha-sub-1"},
		{"plain_id-42", "plain_id-42"},
		{"", "container"},
		{"../../etc/passwd", "------etc-passwd"},
		// Path traversal hardening on untrusted @chatroom inputs
		{"../secret@chatroom", "---secret"},
		{"foo/bar@chatroom", "foo-bar"},
		{"@chatroom", "container"},
	}
	for _, tc := range cases {
		got := SanitizeProfileSuffix(tc.in)
		if got != tc.want {
			t.Errorf("SanitizeProfileSuffix(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if strings.Contains(got, "..") || strings.ContainsAny(got, `/\`) {
			t.Errorf("SanitizeProfileSuffix(%q) produced unsafe suffix %q", tc.in, got)
		}
	}
}

func TestNewFileProviderValidation(t *testing.T) {
	if _, err := NewFileProvider(config.MemoryConfig{Provider: "file"}); err == nil {
		t.Fatal("expected error for empty dir")
	}
	if _, err := NewFileProvider(config.MemoryConfig{
		Provider: "file",
		File:     config.FileMemoryConfig{Dir: "relative/memory"},
	}); err == nil {
		t.Fatal("expected error for relative dir")
	}
	dir := t.TempDir()
	p, err := NewFileProvider(config.MemoryConfig{
		Provider: "file",
		File:     config.FileMemoryConfig{Dir: dir},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p.Name() != "file" || !p.Enabled() {
		t.Fatalf("unexpected provider identity: name=%q enabled=%v", p.Name(), p.Enabled())
	}
	if p.windowDays != defaultFileWindowDays || p.maxItems != defaultFileMaxItems || p.maxRunes != defaultFileMaxRunes {
		t.Fatalf("unexpected defaults: window=%d maxItems=%d maxRunes=%d", p.windowDays, p.maxItems, p.maxRunes)
	}
	if err := p.RetainAsync(RetainRequest{BankID: "100@chatroom", Content: "ignored"}); err != nil {
		t.Fatalf("RetainAsync should be clean no-op, got %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close should be clean no-op, got %v", err)
	}
}

func TestFileProviderHealth(t *testing.T) {
	base := t.TempDir()
	validDir := filepath.Join(base, "memory")
	if err := os.Mkdir(validDir, 0700); err != nil {
		t.Fatal(err)
	}
	p, err := NewFileProvider(config.MemoryConfig{
		Provider: "file",
		File:     config.FileMemoryConfig{Dir: validDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Health(context.Background()); err != nil {
		t.Fatalf("expected healthy dir, got %v", err)
	}

	// Context cancellation is honored.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.Health(canceled); err == nil {
		t.Fatal("expected error on canceled context")
	}

	// Missing directory fails Health.
	missing, err := NewFileProvider(config.MemoryConfig{
		Provider: "file",
		File:     config.FileMemoryConfig{Dir: filepath.Join(base, "does-not-exist")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := missing.Health(context.Background()); err == nil {
		t.Fatal("expected error for missing rootDir")
	}

	// Symlink root directory fails Health.
	symlinkRoot := filepath.Join(base, "link-memory")
	if err := os.Symlink(validDir, symlinkRoot); err != nil {
		t.Fatal(err)
	}
	symP, err := NewFileProvider(config.MemoryConfig{
		Provider: "file",
		File:     config.FileMemoryConfig{Dir: symlinkRoot},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := symP.Health(context.Background()); err == nil {
		t.Fatal("expected error for symlink rootDir")
	}

	// Regular file instead of directory fails Health.
	regFile := filepath.Join(base, "not-a-dir")
	if err := os.WriteFile(regFile, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	fileP, err := NewFileProvider(config.MemoryConfig{
		Provider: "file",
		File:     config.FileMemoryConfig{Dir: regFile},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := fileP.Health(context.Background()); err == nil {
		t.Fatal("expected error when rootDir is regular file")
	}
}

func TestFileProviderMissingContainerFailOpenAndTraversal(t *testing.T) {
	base := t.TempDir()
	rootDir := filepath.Join(base, "memory")
	if err := os.Mkdir(rootDir, 0700); err != nil {
		t.Fatal(err)
	}
	// Create a sibling directory outside rootDir to prove traversal cannot read it.
	writeMemoryFile(t, filepath.Join(base, "secret", "layer2", "daily", "2026-12-05.md"), "- [fact] top secret\n", 0600)

	p, err := NewFileProvider(config.MemoryConfig{
		Provider: "file",
		File:     config.FileMemoryConfig{Dir: rootDir},
	})
	if err != nil {
		t.Fatal(err)
	}

	// New group without directory returns empty without error.
	items, err := p.Recall(context.Background(), RecallRequest{BankID: "99999@chatroom", Query: "hello"})
	if err != nil || len(items) != 0 {
		t.Fatalf("expected fail-open empty recall, got items=%+v err=%v", items, err)
	}

	// Traversal attempts must never escape rootDir.
	for _, badID := range []string{"../secret", "../secret@chatroom", "../../secret"} {
		items, err := p.Recall(context.Background(), RecallRequest{BankID: badID, Query: "secret"})
		if err != nil {
			t.Fatalf("unexpected error for %q: %v", badID, err)
		}
		if len(items) != 0 {
			t.Fatalf("path traversal succeeded for %q: %+v", badID, items)
		}
	}
}

func TestFileProviderRejectsSymlinksAndUnsafePermissions(t *testing.T) {
	base := t.TempDir()
	rootDir := filepath.Join(base, "memory")
	dailyDir := filepath.Join(rootDir, "100", "layer2", "daily")
	archiveDir := filepath.Join(rootDir, "100", "layer2", "archive")
	if err := os.MkdirAll(dailyDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(archiveDir, 0700); err != nil {
		t.Fatal(err)
	}

	// Valid 0600 daily file.
	writeMemoryFile(t, filepath.Join(dailyDir, "2026-12-04.md"), "# 2026-12-04\n- [fact] Safe private entry\n", 0600)

	// Unsafe 0644 daily file (group/world readable) -> must be rejected.
	writeMemoryFile(t, filepath.Join(dailyDir, "2026-12-05.md"), "- [fact] Unsafe 0644 entry\n", 0644)

	// Unsafe 0640 daily file (group readable) -> must be rejected.
	writeMemoryFile(t, filepath.Join(dailyDir, "2026-12-03.md"), "- [fact] Unsafe 0640 entry\n", 0640)

	// Symlink daily file pointing to a valid 0600 file -> must be rejected.
	target := filepath.Join(base, "outside.md")
	writeMemoryFile(t, target, "- [fact] Symlinked entry\n", 0600)
	if err := os.Symlink(target, filepath.Join(dailyDir, "2026-12-06.md")); err != nil {
		t.Fatal(err)
	}

	// Symlink archive file -> must be rejected.
	if err := os.Symlink(target, filepath.Join(archiveDir, "weekly-2026-W49.md")); err != nil {
		t.Fatal(err)
	}

	p, err := NewFileProvider(config.MemoryConfig{
		Provider: "file",
		File:     config.FileMemoryConfig{Dir: rootDir},
	})
	if err != nil {
		t.Fatal(err)
	}

	items, err := p.Recall(context.Background(), RecallRequest{BankID: "100@chatroom", Query: "entry"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected exactly 1 safe item, got %d: %+v", len(items), items)
	}
	if items[0].ID != "2026-12-04.md#1" || !strings.Contains(items[0].Content, "Safe private entry") {
		t.Fatalf("unexpected item: %+v", items[0])
	}

	// Symlinked container directory must be rejected.
	if err := os.Symlink(filepath.Join(rootDir, "100"), filepath.Join(rootDir, "200")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Recall(context.Background(), RecallRequest{BankID: "200@chatroom", Query: "entry"}); err == nil {
		t.Fatal("expected error for symlinked container directory")
	}
}

func TestFileProviderDailyNewestFirstWindowAndLatestArchive(t *testing.T) {
	rootDir := t.TempDir()
	dailyDir := filepath.Join(rootDir, "v2ex-go", "layer2", "daily")
	archiveDir := filepath.Join(rootDir, "v2ex-go", "layer2", "archive")

	writeMemoryFile(t, filepath.Join(dailyDir, "2026-12-05.md"), "# 2026-12-05\n- [decision] Dec 5 decision\n", 0600)
	writeMemoryFile(t, filepath.Join(dailyDir, "2026-12-04.md"), "- [fact] Dec 4 fact\n", 0600)
	writeMemoryFile(t, filepath.Join(dailyDir, "2026-12-03.md"), "- [topic] Dec 3 topic outside window\n", 0600)
	writeMemoryFile(t, filepath.Join(dailyDir, "notes.md"), "- ignored non-date file\n", 0600)

	writeMemoryFile(t, filepath.Join(archiveDir, "weekly-2026-W48.md"), "- [fact] Older weekly archive\n", 0600)
	writeMemoryFile(t, filepath.Join(archiveDir, "weekly-2026-W49.md"), "- [preference] Latest weekly archive\n", 0600)

	p, err := NewFileProvider(config.MemoryConfig{
		Provider: "file",
		File: config.FileMemoryConfig{
			Dir:        rootDir,
			WindowDays: 2,
			MaxItems:   8,
			MaxRunes:   2400,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	items, err := p.Recall(context.Background(), RecallRequest{BankID: "v2ex:go", Query: "decision"})
	if err != nil {
		t.Fatalf("recall failed: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("expected 3 items (2 daily + 1 latest weekly), got %d: %+v", len(items), items)
	}
	wantIDs := []string{"2026-12-05.md#1", "2026-12-04.md#1", "weekly-2026-W49.md#1"}
	wantKinds := []string{"decision", "fact", "preference"}
	for i := range wantIDs {
		if items[i].ID != wantIDs[i] {
			t.Errorf("item[%d].ID = %q, want %q", i, items[i].ID, wantIDs[i])
		}
		if items[i].Kind != wantKinds[i] {
			t.Errorf("item[%d].Kind = %q, want %q", i, items[i].Kind, wantKinds[i])
		}
		if items[i].Source != "file" {
			t.Errorf("item[%d].Source = %q, want file", i, items[i].Source)
		}
	}
}

func TestFileProviderIDFRankingAndBudgets(t *testing.T) {
	rootDir := t.TempDir()
	dailyDir := filepath.Join(rootDir, "888", "layer2", "daily")
	archiveDir := filepath.Join(rootDir, "888", "layer2", "archive")

	writeMemoryFile(t, filepath.Join(dailyDir, "2026-12-05.md"), strings.Join([]string{
		"- [decision] 今天确定周末群内停机维护两小时",
		"- [topic] 讨论下周直播主题与嘉宾安排",
		"- [fact] 测试环境已经升级到 Go 1.23",
	}, "\n")+"\n", 0600)

	writeMemoryFile(t, filepath.Join(dailyDir, "2026-12-04.md"), strings.Join([]string{
		"- [fact] 社区每周三晚八点举办答疑活动",
		"- [preference] 群友偏好简短直给的排查命令",
		"- [commitment] 小明周五前补齐部署文档",
	}, "\n")+"\n", 0600)

	writeMemoryFile(t, filepath.Join(dailyDir, "2026-12-01.md"), strings.Join([]string{
		"- [fact] Magpie 网关熔断阈值为连续失败 5 次自动切备用路由",
		"- [topic] 讨论前端图标库替换方案",
	}, "\n")+"\n", 0600)

	writeMemoryFile(t, filepath.Join(archiveDir, "weekly-2026-W48.md"), strings.Join([]string{
		"- [fact] Magpie 网关配置文件位于 configs/magpie.yaml 并仅监听回环地址",
		"- [preference] 群内技术分享避免长篇大论",
	}, "\n")+"\n", 0600)

	p, err := NewFileProvider(config.MemoryConfig{
		Provider: "file",
		File: config.FileMemoryConfig{
			Dir:        rootDir,
			WindowDays: 7,
			MaxItems:   4,
			MaxRunes:   2400,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	items, err := p.Recall(context.Background(), RecallRequest{
		BankID: "888@chatroom",
		Query:  "Magpie 网关熔断配置在哪看？",
	})
	if err != nil {
		t.Fatalf("recall failed: %v", err)
	}
	if len(items) != 4 {
		t.Fatalf("expected 4 items under maxItems=4, got %d: %+v", len(items), items)
	}

	// Must guarantee newest entries (2026-12-05.md#1 and #2) AND surface both Magpie entries via IDF.
	gotIDs := make([]string, len(items))
	for i, it := range items {
		gotIDs[i] = it.ID
	}
	wantIDs := []string{"2026-12-05.md#1", "2026-12-05.md#2", "2026-12-01.md#1", "weekly-2026-W48.md#1"}
	for i, want := range wantIDs {
		if gotIDs[i] != want {
			t.Fatalf("got IDs %v, want %v", gotIDs, wantIDs)
		}
	}

	// Verify maxRunes budget enforcement strictly.
	tightItems, err := p.Recall(context.Background(), RecallRequest{
		BankID:   "888@chatroom",
		Query:    "Magpie 网关熔断配置",
		MaxItems: 8,
		MaxChars: 120,
	})
	if err != nil {
		t.Fatalf("tight recall failed: %v", err)
	}
	if len(tightItems) == 0 {
		t.Fatal("expected at least 1 item within tight rune budget")
	}
	totalRunes := 0
	for _, it := range tightItems {
		totalRunes += utf8.RuneCountInString(it.Content)
	}
	if totalRunes > 120 {
		t.Fatalf("total runes %d exceeded MaxChars=120", totalRunes)
	}
}

func TestFileProviderRecallHonorsContextCancel(t *testing.T) {
	rootDir := t.TempDir()
	writeMemoryFile(t, filepath.Join(rootDir, "100", "layer2", "daily", "2026-12-05.md"), "- [fact] hello\n", 0600)
	p, err := NewFileProvider(config.MemoryConfig{
		Provider: "file",
		File:     config.FileMemoryConfig{Dir: rootDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Recall(ctx, RecallRequest{BankID: "100@chatroom", Query: "hello"}); err == nil {
		t.Fatal("expected context cancellation error")
	}
}

func writeMemoryFile(t *testing.T, path, content string, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}
