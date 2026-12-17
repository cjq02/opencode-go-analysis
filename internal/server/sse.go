package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"opencode-go-analysis/internal/format"
)

// sseHeartbeat 是 SSE 心跳间隔：保持连接，避免代理/浏览器因空闲断开。
const sseHeartbeat = 25 * time.Second

// livePayload 是推给浏览器的抓取结果快照（字段都按展示需要预格式化）。
type livePayload struct {
	At        string `json:"at"`               // 上次抓取时刻 HH:MM
	Added     int64  `json:"added"`            // 本次新增条数
	Total     int64  `json:"total"`            // 当前总条数
	TotalText string `json:"totalText"`        // 千分位格式，直接展示
	DataUntil string `json:"dataUntil"`        // 最新一条记录时间（“数据截至”）
	Source    string `json:"source,omitempty"` // scheduled / manual，页面区分错误文案
	Err       string `json:"error,omitempty"`  // 上次抓取失败原因
	NextInMs  int64  `json:"nextInMs"`         // 距下次定时抓取毫秒；-1 表示未启用
}

// sseHub 向所有 /api/events 连接广播；慢客户端丢弃本轮，绝不阻塞抓取。
type sseHub struct {
	mu      sync.Mutex
	clients map[chan []byte]struct{}
}

func newSSEHub() *sseHub { return &sseHub{clients: make(map[chan []byte]struct{})} }

func (h *sseHub) subscribe() chan []byte {
	ch := make(chan []byte, 1)
	h.mu.Lock()
	h.clients[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *sseHub) unsubscribe(ch chan []byte) {
	h.mu.Lock()
	delete(h.clients, ch)
	h.mu.Unlock()
}

func (h *sseHub) publish(data []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.clients {
		select {
		case ch <- data:
		default: // 缓冲已满：该客户端下一轮再取，避免拖慢抓取
		}
	}
}

// handleEvents 是 /api/events：连接建立时推一次 state（只刷新数字），
// 之后每次抓取完成推一次 fetch（可附带“新增 N 条/失败原因”）。
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := s.events.subscribe()
	defer s.events.unsubscribe(ch)

	write := func(event string, data []byte) {
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
		flusher.Flush()
	}
	write("state", s.liveJSON())

	beat := time.NewTicker(sseHeartbeat)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case data := <-ch:
			write("fetch", data)
		case <-beat.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// publishLive 把当前状态推给所有已连接的页面（调用方应先更新 nextFetchAt）。
func (s *Server) publishLive() {
	s.events.publish(s.liveJSON())
}

// liveJSON 汇总当前“数据截至 / 总条数 / 上次抓取结果”，用于广播与连接初始推送。
func (s *Server) liveJSON() []byte {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var total int64
	_ = s.st.CountAll(ctx, s.ws, &total)
	var until string
	if ms, err := s.st.LatestTimeCreated(ctx, s.ws); err == nil && ms > 0 {
		until = time.UnixMilli(ms).Format("2006-01-02 15:04")
	}
	fi := s.fetchInfoSnapshot()
	p := livePayload{
		Added:     fi.Added,
		Total:     total,
		TotalText: format.Thousands(total),
		DataUntil: until,
		Source:    fi.Source,
		Err:       fi.Err,
		NextInMs:  s.nextFetchInMs(),
	}
	if !fi.At.IsZero() {
		p.At = fi.At.Format("15:04")
	}
	b, err := json.Marshal(p)
	if err != nil {
		return []byte(`{}`)
	}
	return b
}
