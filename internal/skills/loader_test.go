package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadCatalogAndResolve(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, "faq-helper")
	if err := os.MkdirAll(skillDir, 0755); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: faq-helper\ndescription: Helps answer FAQs.\ntags: [faq, demo]\n---\nAlways keep replies concise.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "flat-skill.md"), []byte("Flat skill body"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "oversized.md"), []byte(strings.Repeat("x", 512)), 0644); err != nil {
		t.Fatal(err)
	}

	reg, err := Load([]string{dir}, 256, 512)
	if err != nil {
		t.Fatal(err)
	}
	cat := reg.Catalog()
	if len(cat) != 2 {
		t.Fatalf("expected 2 valid skills, got %+v", cat)
	}
	resolved, missing := reg.Resolve([]string{"faq-helper", "nonexistent", "../escape"})
	if len(resolved) != 1 || resolved[0].ID != "faq-helper" || resolved[0].Description != "Helps answer FAQs." || len(resolved[0].Tags) != 2 {
		t.Fatalf("unexpected resolved: %+v", resolved)
	}
	if len(missing) != 2 {
		t.Fatalf("expected 2 missing skills, got %v", missing)
	}
}
