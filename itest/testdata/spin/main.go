// Command spin plays a busy child for the end-to-end test of exit usage: it uses a second of CPU
// time and exits with code 3.
package main

import (
	"os"
	"syscall"
	"time"
)

func main() {
	var ru syscall.Rusage
	for {
		if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
			os.Exit(1)
		}
		if time.Duration(ru.Utime.Nano()+ru.Stime.Nano()) >= time.Second {
			os.Exit(3)
		}
	}
}
