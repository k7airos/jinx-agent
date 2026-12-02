package skills

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var skillIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

type SkillSummary struct {
	ID          string   `json:"id"`
	Description string   `json:"description"`
	Tags        []string `json:"tags,omitempty"`
}

type Skill struct {
	SkillSummary
	Body string `json:"-"`
}

type Registry struct {
	skills        map[string]Skill
	order         []string
	maxTotalBytes int
}

func Load(dirs []string, maxSkillBytes, maxTotalBytes int) (*Registry, error) {
	if maxSkillBytes <= 0 {
		maxSkillBytes = 16384
	}
	if maxTotalBytes <= 0 {
		maxTotalBytes = 32768
	}
	reg := &Registry{
		skills:        map[string]Skill{},
		maxTotalBytes: maxTotalBytes,
	}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			var id, filePath string
			if entry.IsDir() {
				candidate := filepath.Join(dir, entry.Name(), "SKILL.md")
				if _, err := os.Stat(candidate); err != nil {
					continue
				}
				id = entry.Name()
				filePath = candidate
			} else if strings.HasSuffix(entry.Name(), ".md") {
				id = strings.TrimSuffix(entry.Name(), ".md")
				filePath = filepath.Join(dir, entry.Name())
			} else {
				continue
			}
			if !skillIDPattern.MatchString(id) {
				continue
			}
			if _, exists := reg.skills[id]; exists {
				continue
			}
			data, err := readLimited(filePath, maxSkillBytes)
			if err != nil {
				continue
			}
			sk := parseSkill(id, string(data))
			if strings.TrimSpace(sk.Body) == "" {
				continue
			}
			reg.skills[id] = sk
			reg.order = append(reg.order, id)
		}
	}
	sort.Strings(reg.order)
	return reg, nil
}

func readLimited(path string, limit int) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil || len(data) > limit {
		return nil, os.ErrInvalid
	}
	return data, nil
}

func parseSkill(id, raw string) Skill {
	sk := Skill{SkillSummary: SkillSummary{ID: id}}
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	if strings.HasPrefix(normalized, "---\n") {
		if end := strings.Index(normalized[4:], "\n---\n"); end >= 0 {
			header := normalized[4 : 4+end]
			sk.Body = strings.TrimSpace(normalized[4+end+5:])
			for _, line := range strings.Split(header, "\n") {
				key, val, ok := strings.Cut(line, ":")
				if !ok {
					continue
				}
				key = strings.ToLower(strings.TrimSpace(key))
				val = strings.Trim(strings.TrimSpace(val), `"'`)
				switch key {
				case "description":
					sk.Description = val
				case "tags":
					val = strings.Trim(val, "[]")
					for _, part := range strings.Split(val, ",") {
						tag := strings.Trim(strings.TrimSpace(part), `"'`)
						if tag != "" {
							sk.Tags = append(sk.Tags, tag)
						}
					}
				}
			}
			return sk
		}
	}
	sk.Body = strings.TrimSpace(normalized)
	return sk
}

func (r *Registry) Count() int {
	if r == nil {
		return 0
	}
	return len(r.order)
}

func (r *Registry) Catalog() []SkillSummary {
	if r == nil {
		return []SkillSummary{}
	}
	out := make([]SkillSummary, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.skills[id].SkillSummary)
	}
	return out
}

func (r *Registry) Get(id string) (Skill, bool) {
	if r == nil {
		return Skill{}, false
	}
	sk, ok := r.skills[id]
	return sk, ok
}

func (r *Registry) Resolve(allowedIDs []string) ([]Skill, []string) {
	if r == nil || len(allowedIDs) == 0 {
		return nil, nil
	}
	var resolved []Skill
	var missing []string
	seen := map[string]bool{}
	totalBytes := 0
	for _, id := range allowedIDs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if !skillIDPattern.MatchString(id) {
			missing = append(missing, id)
			continue
		}
		sk, ok := r.skills[id]
		if !ok {
			missing = append(missing, id)
			continue
		}
		if totalBytes+len(sk.Body) > r.maxTotalBytes {
			missing = append(missing, id)
			continue
		}
		totalBytes += len(sk.Body)
		resolved = append(resolved, sk)
	}
	return resolved, missing
}
