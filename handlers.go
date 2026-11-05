package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
)

type Handler struct {
	jobMgr *JobManager
}

func cleanPath(p string) string {
	return filepath.Clean(strings.Trim(strings.TrimSpace(p), `"`))
}

func (h *Handler) runJob(w http.ResponseWriter, work func(ctx context.Context, job *Job) ([]string, error)) {
	job, ctx := h.jobMgr.CreateJob()
	go func() {
		files, err := work(ctx, job)
		if err != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				job.MarkCanceled()
			} else {
				job.Fail(err)
			}
			return
		}
		job.Complete(files)
	}()
	writeJSON(w, map[string]string{"job_id": job.ID})
}

func (h *Handler) handleSplit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req SplitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Path == "" {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}
	req.Path = cleanPath(req.Path)
	if isStaged(req.Path) && strings.TrimSpace(req.OutDir) == "" {
		http.Error(w, stagedNeedsOutDir, http.StatusBadRequest)
		return
	}
	if req.Mode != "encode" {
		req.Mode = "copy"
	}
	h.runJob(w, func(ctx context.Context, job *Job) ([]string, error) {
		return ExecuteSplit(ctx, job, req)
	})
}

func (h *Handler) handleMerge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req MergeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Paths) == 0 {
		http.Error(w, "Invalid request", http.StatusBadRequest)
		return
	}
	if req.Mode != "horizontal" && req.Mode != "vertical" {
		http.Error(w, "mode must be horizontal or vertical", http.StatusBadRequest)
		return
	}
	for i := range req.Paths {
		req.Paths[i] = cleanPath(req.Paths[i])
	}
	if strings.TrimSpace(req.OutDir) == "" && isStaged(req.Paths[0]) {
		http.Error(w, stagedNeedsOutDir, http.StatusBadRequest)
		return
	}
	h.runJob(w, func(ctx context.Context, job *Job) ([]string, error) {
		out, err := ExecuteMerge(ctx, job, req)
		if err != nil {
			return nil, err
		}
		return []string{out}, nil
	})
}

func (h *Handler) handleJobRouting(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 4 {
		http.NotFound(w, r)
		return
	}
	job := h.jobMgr.Get(parts[2])
	if job == nil {
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}

	switch action := parts[3]; action {
	case "cancel", "pause", "resume":
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		switch action {
		case "cancel":
			job.Cancel()
		case "pause":
			job.Pause()
		case "resume":
			job.Resume()
		}
		writeJSON(w, map[string]string{"status": "ok"})

	case "events":
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")

		ch, initEvt := job.Subscribe()
		defer job.Unsubscribe(ch)

		send := func(evt JobEvent) {
			data, _ := json.Marshal(evt)
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}
		send(initEvt)
		if initEvt.Status.Terminal() {
			return
		}
		for {
			select {
			case <-r.Context().Done():
				return
			case evt, ok := <-ch:
				if !ok {
					return
				}
				send(evt)
				if evt.Status.Terminal() {
					return
				}
			}
		}

	default:
		http.NotFound(w, r)
	}
}
