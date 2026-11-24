package protocol

import (
	"bytes"
	"encoding/json"
	"io"
	"sync"
	"time"
)

// Request represents a JSON command sent from client/bridge to worker.
type Request struct {
	Token  string                 `json:"token,omitempty"`
	Host   string                 `json:"host,omitempty"`
	ID     string                 `json:"id,omitempty"`
	Action string                 `json:"action"`
	Args   map[string]interface{} `json:"args,omitempty"`
}

// Event represents a line-delimited JSON event emitted by the worker.
type Event struct {
	ID      string `json:"id,omitempty"`
	Event   string `json:"event"`
	Data    string `json:"data,omitempty"`
	Code    int    `json:"code,omitempty"`
	PID     int    `json:"pid,omitempty"`
	Message string `json:"message,omitempty"`
}

// ChunkedEventWriter buffers stdout/stderr chunks (up to maxBytes or flushInterval)
// to minimize TCP/SSH packet overhead on high-latency links.
type ChunkedEventWriter struct {
	mu            sync.Mutex
	reqID         string
	eventType     string
	out           io.Writer
	buf           bytes.Buffer
	maxBytes      int
	flushInterval time.Duration
	timer         *time.Timer
	closed        bool
}

func NewChunkedEventWriter(reqID, eventType string, out io.Writer) *ChunkedEventWriter {
	return &ChunkedEventWriter{
		reqID:         reqID,
		eventType:     eventType,
		out:           out,
		maxBytes:      16 * 1024, // 16 KB
		flushInterval: 15 * time.Millisecond,
	}
}

func (w *ChunkedEventWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		return 0, io.ErrClosedPipe
	}

	w.buf.Write(p)
	if w.buf.Len() >= w.maxBytes {
		w.flushLocked()
		return len(p), nil
	}

	if w.timer == nil {
		w.timer = time.AfterFunc(w.flushInterval, func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			if !w.closed && w.buf.Len() > 0 {
				w.flushLocked()
			}
		})
	}
	return len(p), nil
}

func (w *ChunkedEventWriter) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.flushLocked()
	return nil
}

func (w *ChunkedEventWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	w.flushLocked()
	return nil
}

func (w *ChunkedEventWriter) flushLocked() {
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	if w.buf.Len() == 0 {
		return
	}
	data := w.buf.String()
	w.buf.Reset()

	ev := Event{
		ID:    w.reqID,
		Event: w.eventType,
		Data:  data,
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	_, _ = w.out.Write(raw)
}

// WriteRawEvent writes an immediate control event (ready, pong, exit, error).
func WriteRawEvent(out io.Writer, ev Event) error {
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	_, err = out.Write(raw)
	return err
}
