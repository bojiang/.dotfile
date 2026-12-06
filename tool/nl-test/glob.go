package nltest

import (
	"io/fs"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

var defaultIgnoredDirs = map[string]bool{
	".git":         true,
	".nl-test":     true,
	".worktrees":   true,
	"node_modules": true,
	"bin":          true,
}

// matchGlob reports whether slash-separated relPath matches pattern.
// Supports '*', '?', and '**' path segments.
func matchGlob(pattern, relPath string) bool {
	pattern = strings.TrimPrefix(strings.TrimSpace(pattern), "./")
	relPath = strings.TrimPrefix(relPath, "./")
	if pattern == "" {
		return false
	}
	if pattern == "**" {
		return true
	}
	pSegs := strings.Split(pattern, "/")
	rSegs := strings.Split(relPath, "/")
	return matchSegments(pSegs, rSegs)
}

func matchSegments(pSegs, rSegs []string) bool {
	for len(pSegs) > 0 {
		p := pSegs[0]
		if p == "**" {
			// Collapse consecutive '**' segments.
			for len(pSegs) > 1 && pSegs[1] == "**" {
				pSegs = pSegs[1:]
			}
			if len(pSegs) == 1 {
				return true
			}
			for i := 0; i <= len(rSegs); i++ {
				if matchSegments(pSegs[1:], rSegs[i:]) {
					return true
				}
			}
			return false
		}
		if len(rSegs) == 0 {
			return false
		}
		matched, err := path.Match(p, rSegs[0])
		if err != nil || !matched {
			return false
		}
		pSegs = pSegs[1:]
		rSegs = rSegs[1:]
	}
	return len(rSegs) == 0
}

// resolveContextFiles lists repo-relative regular files matching any pattern.
func resolveContextFiles(repoRoot string, patterns []string) ([]string, error) {
	if len(patterns) == 0 {
		return nil, nil
	}
	var matched []string
	err := filepath.WalkDir(repoRoot, func(p string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if p != repoRoot && defaultIgnoredDirs[entry.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(repoRoot, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for _, pattern := range patterns {
			if matchGlob(pattern, rel) {
				matched = append(matched, rel)
				break
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(matched)
	return matched, nil
}
