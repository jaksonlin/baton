package web

import (
	"net/http"
	"strconv"
)

// LogReader is optionally implemented by SyncController to expose trailing client log lines.
type LogReader interface {
	ReadLogs(maxLines int) (logPath, content string, err error)
}

func mountLogRoute(mux *http.ServeMux, ctrl SyncController) {
	mux.HandleFunc("GET /api/logs", func(w http.ResponseWriter, r *http.Request) {
		lr, ok := ctrl.(LogReader)
		if !ok {
			writeErr(w, http.StatusNotImplemented, "client file logging is unavailable in this mode")
			return
		}
		lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
		logPath, content, err := lr.ReadLogs(lines)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"log_path": logPath,
			"content":  content,
		})
	})
}
