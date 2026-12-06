//go:build !production

package rest

import (
	"encoding/json"
	"io"
	"net/http"
	"time"
)

func (s *Server) writeAudit(record *RequestRecord, started time.Time, response *statusWriter) {
	record.CompletedAt = time.Now().UTC()
	record.DurationMs = float64(time.Since(started)) / float64(time.Millisecond)
	record.Status = response.status
	if record.Status == 0 {
		record.Status = http.StatusOK
	}
	record.Outcome = "success"
	if record.Status >= 400 {
		record.Outcome = "error"
	}
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	if s.auditFailed {
		return
	}
	data, err := json.Marshal(record)
	if err == nil {
		var n int
		data = append(data, '\n')
		n, err = s.RequestLog.Write(data)
		if err == nil && n != len(data) {
			err = io.ErrShortWrite
		}
	}
	if err != nil && !s.auditFailed {
		s.auditFailed = true
		if s.OnLogError != nil {
			s.OnLogError(err)
		}
	}
}
