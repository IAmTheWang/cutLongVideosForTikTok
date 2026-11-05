package main

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

var videoExts = map[string]bool{
	".mp4": true, ".mov": true, ".mkv": true, ".avi": true, ".webm": true, ".flv": true,
	".wmv": true, ".m4v": true, ".ts": true, ".mts": true, ".m2ts": true, ".mpg": true,
	".mpeg": true, ".3gp": true,
}

type Entry struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	IsDir    bool   `json:"is_dir"`
	Type     string `json:"type"` // upper-case extension, "Folder" for directories
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"` // unix seconds
}

type FileInfo struct {
	Entry
	ProbeResult
}

type Place struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (h *Handler) handlePlaces(w http.ResponseWriter, r *http.Request) {
	var places []Place
	if home, err := os.UserHomeDir(); err == nil {
		places = append(places, Place{"Home", home})
		for _, n := range []string{"Desktop", "Downloads", "Videos", "Movies"} {
			p := filepath.Join(home, n)
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				places = append(places, Place{n, p})
			}
		}
	}
	if runtime.GOOS == "windows" {
		for c := 'C'; c <= 'Z'; c++ {
			root := string(c) + `:\`
			if _, err := os.Stat(root); err == nil {
				places = append(places, Place{string(c) + ":", root})
			}
		}
	} else {
		places = append(places, Place{"/", "/"})
	}
	writeJSON(w, places)
}

func (h *Handler) handleBrowse(w http.ResponseWriter, r *http.Request) {
	dir := r.URL.Query().Get("dir")
	if dir == "" {
		dir, _ = os.UserHomeDir()
	}
	dir = filepath.Clean(dir)

	items, err := os.ReadDir(dir)
	if err != nil {
		http.Error(w, "Cannot open folder: "+err.Error(), http.StatusBadRequest)
		return
	}

	entries := make([]Entry, 0, len(items))
	for _, it := range items {
		name := it.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		info, err := it.Info()
		if err != nil {
			continue
		}
		ext := strings.ToLower(filepath.Ext(name))
		e := Entry{Name: name, Path: filepath.Join(dir, name), Modified: info.ModTime().Unix()}
		if it.IsDir() {
			e.IsDir = true
			e.Type = "Folder"
		} else if videoExts[ext] {
			e.Type = strings.ToUpper(strings.TrimPrefix(ext, "."))
			e.Size = info.Size()
		} else {
			continue
		}
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	parent := filepath.Dir(dir)
	if parent == dir {
		parent = ""
	}
	writeJSON(w, map[string]any{"dir": dir, "parent": parent, "entries": entries})
}

// handleProbe returns file metadata (name, type, size, modified) plus ffprobe data.
func (h *Handler) handleProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Path == "" {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}
	p := filepath.Clean(strings.Trim(strings.TrimSpace(req.Path), `"`))
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		http.Error(w, "File not found: "+p, http.StatusBadRequest)
		return
	}
	pr, err := ProbeVideo(p)
	if err != nil {
		http.Error(w, "Not a readable video: "+p, http.StatusBadRequest)
		return
	}
	ext := strings.TrimPrefix(strings.ToUpper(filepath.Ext(p)), ".")
	writeJSON(w, FileInfo{
		Entry:       Entry{Name: st.Name(), Path: p, Type: ext, Size: st.Size(), Modified: st.ModTime().Unix()},
		ProbeResult: *pr,
	})
}

func (h *Handler) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, GetCapabilities())
}

// handleReveal opens the OS file manager on a file produced by a job.
func (h *Handler) handleReveal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		JobID string `json:"job_id"`
		Index int    `json:"index"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}
	job := h.jobMgr.Get(req.JobID)
	if job == nil {
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}
	p, ok := job.FileAt(req.Index)
	if !ok {
		http.Error(w, "File not found", http.StatusNotFound)
		return
	}
	switch runtime.GOOS {
	case "windows":
		_ = exec.Command("explorer", "/select,"+filepath.Clean(p)).Start()
	case "darwin":
		_ = exec.Command("open", "-R", p).Start()
	default:
		_ = exec.Command("xdg-open", filepath.Dir(p)).Start()
	}
	writeJSON(w, map[string]string{"status": "ok"})
}
