package main

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/iSerganov/dashcam/internal/service"
)

// maxLog is how large the log file may grow before cutLog empties it.
const maxLog = 5 << 20

// launchdLog returns stderr when launchd started dashcamd as the installed service, and so sends
// it to a file that nothing else keeps small. It returns nil for a dashcamd started by hand.
func launchdLog(getenv func(string) string, stderr *os.File) *os.File {
	if getenv("XPC_SERVICE_NAME") != service.Label {
		return nil
	}
	return stderr
}

// cutLog empties the log file once it is over maxLog. launchd holds the file open for as long as
// dashcamd runs, so a new file in its place would stay empty.
func (r *recorder) cutLog(ctx context.Context) {
	if r.log == nil {
		return
	}
	info, err := r.log.Stat()
	if err == nil && (!info.Mode().IsRegular() || info.Size() <= maxLog) {
		return
	}
	if err == nil {
		_, seekErr := r.log.Seek(0, io.SeekStart)
		err = errors.Join(r.log.Truncate(0), seekErr)
	}
	if err != nil {
		r.logger.WarnContext(ctx, "emptying the log failed", "err", err)
	}
}
