package main

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"
)

type JobStatus string

const (
	StatusPending   JobStatus = "pending"
	StatusRunning   JobStatus = "running"
	StatusPaused    JobStatus = "paused"
	StatusCompleted JobStatus = "completed"
	StatusFailed    JobStatus = "failed"
	StatusCanceled  JobStatus = "canceled"
)

func (s JobStatus) Terminal() bool {
	return s == StatusCompleted || s == StatusFailed || s == StatusCanceled
}

type JobEvent struct {
	Status   JobStatus `json:"status"`
	Progress float64   `json:"progress"`
	Message  string    `json:"message"`
	Files    []string  `json:"files,omitempty"`
	Error    string    `json:"error,omitempty"`
}

type Job struct {
	ID        string
	Status    JobStatus
	Progress  float64
	Message   string
	Files     []string
	Error     string
	Cancel    context.CancelFunc
	paused    bool
	proc      *os.Process
	mu        sync.RWMutex
	listeners []chan JobEvent
}

func (j *Job) event() JobEvent {
	return JobEvent{Status: j.Status, Progress: j.Progress, Message: j.Message, Files: j.Files, Error: j.Error}
}

// SetProc registers the running ffmpeg process. If the job is paused (e.g. between
// segments) the new process is suspended immediately.
func (j *Job) SetProc(p *os.Process) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.proc = p
	if j.paused && p != nil {
		_ = suspendProcess(p)
	}
}

func (j *Job) ClearProc() {
	j.mu.Lock()
	j.proc = nil
	j.mu.Unlock()
}

// Pause suspends the current ffmpeg process; progress is kept and Resume continues from it.
func (j *Job) Pause() bool {
	j.mu.Lock()
	if j.Status.Terminal() || j.paused {
		j.mu.Unlock()
		return false
	}
	j.paused = true
	if j.proc != nil {
		_ = suspendProcess(j.proc)
	}
	j.Status = StatusPaused
	j.Message = "Paused"
	evt := j.event()
	j.mu.Unlock()
	j.broadcast(evt)
	return true
}

func (j *Job) Resume() bool {
	j.mu.Lock()
	if j.Status.Terminal() || !j.paused {
		j.mu.Unlock()
		return false
	}
	j.paused = false
	if j.proc != nil {
		_ = resumeProcess(j.proc)
	}
	j.Status = StatusRunning
	j.Message = "Resumed"
	evt := j.event()
	j.mu.Unlock()
	j.broadcast(evt)
	return true
}

func (j *Job) UpdateProgress(p float64, msg string) {
	j.mu.Lock()
	j.Progress = p
	if !j.paused {
		j.Message = msg
		j.Status = StatusRunning
	}
	evt := j.event()
	j.mu.Unlock()
	j.broadcast(evt)
}

func (j *Job) Complete(files []string) {
	j.mu.Lock()
	j.Progress = 100.0
	j.Status = StatusCompleted
	j.Message = "Done"
	j.Files = files
	j.paused = false
	evt := j.event()
	j.mu.Unlock()
	j.broadcast(evt)
}

func (j *Job) Fail(err error) {
	j.mu.Lock()
	j.Status = StatusFailed
	j.Error = err.Error()
	j.Message = "Failed: " + err.Error()
	j.paused = false
	evt := j.event()
	j.mu.Unlock()
	j.broadcast(evt)
}

func (j *Job) MarkCanceled() {
	j.mu.Lock()
	j.Status = StatusCanceled
	j.Message = "Canceled"
	j.paused = false
	evt := j.event()
	j.mu.Unlock()
	j.broadcast(evt)
}

func (j *Job) FileAt(i int) (string, bool) {
	j.mu.RLock()
	defer j.mu.RUnlock()
	if i < 0 || i >= len(j.Files) {
		return "", false
	}
	return j.Files[i], true
}

func (j *Job) Subscribe() (chan JobEvent, JobEvent) {
	j.mu.Lock()
	defer j.mu.Unlock()
	ch := make(chan JobEvent, 10)
	j.listeners = append(j.listeners, ch)
	return ch, j.event()
}

func (j *Job) Unsubscribe(ch chan JobEvent) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for i, l := range j.listeners {
		if l == ch {
			j.listeners = append(j.listeners[:i], j.listeners[i+1:]...)
			close(ch)
			break
		}
	}
}

func (j *Job) broadcast(evt JobEvent) {
	j.mu.RLock()
	defer j.mu.RUnlock()
	for _, l := range j.listeners {
		select {
		case l <- evt:
		default:
			// drop for slow listeners, but never drop terminal/paused state changes
			if evt.Status != StatusRunning {
				select {
				case <-l:
				default:
				}
				select {
				case l <- evt:
				default:
				}
			}
		}
	}
}

type JobManager struct {
	jobs map[string]*Job
	mu   sync.RWMutex
}

func NewJobManager() *JobManager {
	return &JobManager{jobs: make(map[string]*Job)}
}

func (m *JobManager) CreateJob() (*Job, context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()

	id := fmt.Sprintf("%d", time.Now().UnixNano())
	ctx, cancel := context.WithCancel(context.Background())

	job := &Job{
		ID:      id,
		Status:  StatusPending,
		Message: "Starting",
		Cancel:  cancel,
	}
	m.jobs[id] = job
	return job, ctx
}

func (m *JobManager) Get(id string) *Job {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.jobs[id]
}
