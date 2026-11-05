package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Browsers never reveal the real path of a dragged file. To keep outputs next to the
// source video we first try to locate the original by name + size + modified time.
// Only if that fails is the file copied into a private staging folder.

var stagingDir = filepath.Join(os.TempDir(), "cutlongvideos-staging")

func initStaging() {
	// The staging folder is created and owned by this app: safe to reset at startup.
	_ = os.RemoveAll(stagingDir)
	_ = os.MkdirAll(stagingDir, 0755)
}

func isStaged(p string) bool {
	rel, err := filepath.Rel(stagingDir, filepath.Clean(p))
	return err == nil && !strings.HasPrefix(rel, "..") && rel != "."
}

var errFound = errors.New("found")

var skipDirs = map[string]bool{
	"windows": true, "program files": true, "program files (x86)": true, "programdata": true,
	"appdata": true, "node_modules": true, "system volume information": true, "$recycle.bin": true,
}

func findFile(ctx context.Context, root string, maxDepth int, name string, size, modSec int64) string {
	root = filepath.Clean(root)
	baseDepth := strings.Count(root, string(filepath.Separator))
	found := ""
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if p == root {
				return nil
			}
			n := strings.ToLower(d.Name())
			if skipDirs[n] || strings.HasPrefix(n, ".") || strings.Count(p, string(filepath.Separator))-baseDepth > maxDepth {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.EqualFold(d.Name(), name) {
			if info, err := d.Info(); err == nil && info.Size() == size {
				diff := info.ModTime().Unix() - modSec
				if diff < 0 {
					diff = -diff
				}
				if diff <= 2 {
					found = p
					return errFound
				}
			}
		}
		return nil
	})
	return found
}

func (h *Handler) handleResolve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Name     string   `json:"name"`
		Size     int64    `json:"size"`
		Modified int64    `json:"modified"` // ms since epoch (File.lastModified)
		Hints    []string `json:"hints"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}

	var roots []string
	seen := map[string]bool{}
	add := func(p string) {
		p = filepath.Clean(p)
		if p == "" || p == "." || seen[p] {
			return
		}
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			seen[p] = true
			roots = append(roots, p)
		}
	}
	for _, hnt := range req.Hints {
		if hnt != "" {
			add(hnt)
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		for _, n := range []string{"Desktop", "Downloads", "Videos", "Movies", "Documents"} {
			add(filepath.Join(home, n))
		}
		add(home)
	}
	if runtime.GOOS == "windows" {
		for c := 'C'; c <= 'Z'; c++ {
			add(string(c) + `:\`)
		}
	} else {
		add("/")
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	for _, root := range roots {
		if p := findFile(ctx, root, 5, req.Name, req.Size, req.Modified/1000); p != "" {
			writeJSON(w, map[string]any{"path": p, "staged": false})
			return
		}
		if ctx.Err() != nil {
			break
		}
	}
	http.Error(w, "Original location not found", http.StatusNotFound)
}

// handleStage receives the raw file body and stores a private copy (fallback only).
func (h *Handler) handleStage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := filepath.Base(r.URL.Query().Get("name"))
	if name == "" || name == "." || name == string(filepath.Separator) {
		http.Error(w, "Missing name", http.StatusBadRequest)
		return
	}
	ext := filepath.Ext(name)
	dest := uniquePath(stagingDir, strings.TrimSuffix(name, ext), ext)

	out, err := os.Create(dest)
	if err != nil {
		http.Error(w, "Cannot create temp file", http.StatusInternalServerError)
		return
	}
	body := http.MaxBytesReader(w, r.Body, 64<<30)
	_, err = io.Copy(out, body)
	out.Close()
	if err != nil {
		_ = os.Remove(dest)
		http.Error(w, "Upload failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if ms, err := strconv.ParseInt(r.URL.Query().Get("modified"), 10, 64); err == nil && ms > 0 {
		t := time.UnixMilli(ms)
		_ = os.Chtimes(dest, t, t)
	}
	writeJSON(w, map[string]any{"path": dest, "staged": true})
}

const stagedNeedsOutDir = "This video was dragged in and its original folder could not be found. Please choose an output folder first."
