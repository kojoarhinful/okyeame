package desktop

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"
)

const (
	chunkBytes = 3200      // 100 ms of 16 kHz mono 16-bit audio
	batchBytes = 256 << 10 // most audio sent in one upload; the server takes 1 MiB
)

// The default microphone is you; the default speaker's monitor is everyone else.
var devices = map[string]string{"mic": "@DEFAULT_SOURCE@", "tab": "@DEFAULT_MONITOR@"}

type recorder struct {
	cmds []*exec.Cmd
	wg   sync.WaitGroup
	done atomic.Bool
}

// startRecorder captures each source and uploads it. onError reports problems.
func startRecorder(cfg Config, meetingID string, onError func(string)) (*recorder, error) {
	r := &recorder{}
	for source, device := range devices {
		cmd := exec.Command("parec", "--device="+device, "--rate=16000", "--channels=1", "--format=s16le", "--raw", "--latency-msec=30")
		out, err := cmd.StdoutPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			r.stop()
			return nil, fmt.Errorf("cannot record audio (install pulseaudio-utils): %w", err)
		}
		r.cmds = append(r.cmds, cmd)
		queue := make(chan []byte, 6000) // ten minutes of backlog
		url := cfg.Server + "/api/meetings/" + meetingID + "/audio/" + source

		go func() {
			defer close(queue)
			for {
				buf := make([]byte, chunkBytes)
				n, err := io.ReadFull(out, buf)
				if n >= 2 {
					select {
					case queue <- buf[:n-n%2]:
					default:
						onError("The connection is too slow. Some audio was dropped.")
					}
				}
				if err != nil {
					if !r.done.Load() {
						onError("Recording stopped unexpectedly: " + device)
					}
					return
				}
			}
		}()

		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			sent := 0
			for chunk := range queue {
				// on a slow link, send everything already waiting in one
				// request so that the delay does not keep growing.
				for len(queue) > 0 && len(chunk) < batchBytes {
					chunk = append(chunk, <-queue...)
				}
				var err error
				for try := 0; try < 12; try++ {
					if err = upload(url, cfg.Token, chunk); err == nil {
						break
					}
					onError("Audio is not reaching the server: " + err.Error())
					time.Sleep(time.Duration(try+1) * time.Second)
				}
				if err == nil {
					onError("") // clears upload errors only
				} else {
					onError("audio chunk lost after retries: " + err.Error())
				}
				sent++
			}
			if sent == 0 {
				onError("No sound was captured from " + device + ".")
			}
		}()
	}
	return r, nil
}

var uploadClient = &http.Client{Timeout: 10 * time.Second}

func upload(url, token string, chunk []byte) error {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(chunk))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := uploadClient.Do(req)
	if err != nil {
		return errors.New("connection failed")
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return errors.New(res.Status)
	}
	return nil
}

// halt switches capture off at once. Audio already captured is still sent.
func (r *recorder) halt() {
	r.done.Store(true)
	for _, c := range r.cmds {
		_ = c.Process.Kill()
	}
}

// wait returns when the queued audio has been sent.
func (r *recorder) wait() {
	r.wg.Wait()
	for _, c := range r.cmds {
		_ = c.Wait()
	}
}

func (r *recorder) stop() {
	r.halt()
	r.wait()
}
