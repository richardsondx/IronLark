// Package ttyinput coordinates transient terminal readers. Returning from Read
// guarantees the next prompt has exclusive ownership of the input descriptor.
package ttyinput

import (
	"io"
	"os"

	"golang.org/x/sys/unix"
)

func Read(file *os.File, stop <-chan struct{}, consume func([]byte) error) error {
	poll := []unix.PollFd{{Fd: int32(file.Fd()), Events: unix.POLLIN}}
	buf := make([]byte, 8192)
	for {
		select {
		case <-stop:
			return nil
		default:
		}
		n, err := unix.Poll(poll, 40)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		select {
		case <-stop:
			return nil
		default:
		}
		n, err = file.Read(buf)
		if n > 0 {
			if e := consume(buf[:n]); e != nil {
				return e
			}
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.EOF
		}
	}
}
