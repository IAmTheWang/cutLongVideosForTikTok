# cutLongVideosForTikTok

Local Go + ffmpeg tool with a single-page HTML UI. It (1) splits a long video into equal parts that are each under TikTok's 1-hour limit, (2) merges clips into one landscape (1920x1080) video with black bars, (3) merges clips into one portrait (1080x1920) video by center-cropping. Runs only on the user's machine.

## Stack
- Go 1.26, standard library only (no third-party modules).
- `ffmpeg` / `ffprobe` must be on PATH (they run via `os/exec`).
- Frontend: one file, `web/index.html` (vanilla JS, light theme, English UI), embedded with `go:embed`.

## Commands
```bash
go vet ./...
go build -o cutLongVideos.exe .
./cutLongVideos.exe          # serves on 127.0.0.1:8080, falls back to a free port; opens the browser
NO_BROWSER=1 ./cutLongVideos.exe   # don't open the browser (use for tests)
```
There are no unit tests; verify with the API (curl) and the browser pane, using small generated clips in `testdata/` (git-ignored):
```bash
ffmpeg -f lavfi -i testsrc=duration=10:size=1080x1920:rate=30 -c:v libx264 -preset ultrafast -y testdata/test_vert.mp4
```

## Layout
| File | Role |
|---|---|
| `main.go` | Routes, `localOnly` Host/Origin guard (blocks CSRF/DNS rebinding), port fallback |
| `handlers.go` | `/api/split`, `/api/merge`, job control (`events` SSE, `cancel`, `pause`, `resume`) |
| `ffmpeg.go` | ffprobe, split/merge command building, progress parsing (`-progress pipe:1`), `uniquePath`, `resolveOutDir` |
| `encode.go` | `EncodeOptions` (CPU x264/x265 or NVIDIA NVENC, CRF/CQ or bitrate, preset, profile, fps, audio) + whitelist `Normalize()`; NVENC detection |
| `jobs.go` | Job state, SSE listeners, pause/resume state |
| `pause_windows.go`, `pause_other.go` | Suspend/resume ffmpeg (`NtSuspendProcess` / `SIGSTOP`) |
| `files.go` | File browser API (`/api/browse`, `/api/places`), `/api/probe`, `/api/reveal` |
| `drop.go` | Drag-and-drop: locate the original file by name+size+mtime, else stage a temp copy |
| `web/index.html` | All UI |

## Behavior rules (keep these)
- **Output goes next to the source video** by default (first video for merges); the user may override with an output folder. Never offer "download" links; results are shown as paths with a "Show in folder" button.
- **Never overwrite**: outputs use `uniquePath` (`_2`, `_3`, ...). Partial output is removed if ffmpeg fails or is canceled.
- Split uses at most 3540 s (59 min) per part: `parts = ceil(duration / 3540)`, equal length. "Fast copy" (`-c copy`, keyframe cuts, a few seconds of drift) is the default; "Re-encode" is frame-accurate.
- Portrait merge crops the sides (no black bars, no distortion); landscape merge pads (no distortion). Clips without audio get silence (`anullsrc`).
- Pause = suspend the ffmpeg process, Resume continues from the same point. Pause only lasts while the app is running.
- Dropped files: browsers hide real paths, so `/api/resolve` searches for the original. Only if not found is a copy placed in `os.TempDir()/cutlongvideos-staging` (wiped at startup); then an output folder is required.
- All encoder values are validated against whitelists in `Normalize()`; never pass user strings to ffmpeg unvalidated. Use `exec.Command` with an args slice, never a shell.
- UI strings are English. User-visible text is set via `textContent`, never `innerHTML` with file names.

## Gotchas
- Port 8080 is often taken by another local program, so check the actual URL printed at startup instead of assuming 8080.
- Do not `taskkill /IM cutLongVideos.exe` to clean up after tests: it also kills the user's running instance and their job. Stop only the process you started (note its PID).
- Do not delete user files or folders (`output/`, source-folder results) without looking at what is inside and asking first. Only clean up files created for a test.
- `go build` fails or leaves `cutLongVideos.exe~` if the exe is running; the user may have it open.
