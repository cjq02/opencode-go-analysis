package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// 只读模式下手动抓取必须直接拒绝，不能落到 fetchMu/上游。
func TestHandleFetchReadOnly(t *testing.T) {
	s := &Server{readOnly: true}
	rec := httptest.NewRecorder()
	s.handleFetch(rec, httptest.NewRequest(http.MethodPost, "/api/fetch", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
	}
}
