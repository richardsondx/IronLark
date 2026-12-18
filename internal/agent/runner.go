package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/creack/pty"
)

type RunnerServer struct {
	Store      Store
	Workspace  Workspace
	Executable string
	UIArgs     []string

	listenerMu  sync.Mutex
	listener    net.Listener
	masterMu    sync.Mutex
	master      *os.File
	workspaceMu sync.Mutex
	attachMu    sync.Mutex
	attached    net.Conn
	history     ringBuffer
}

func (r *RunnerServer) Run(ctx context.Context) error {
	if err := os.MkdirAll(filepathDir(r.Workspace.SocketPath), 0o755); err != nil {
		return err
	}
	_ = os.Remove(r.Workspace.SocketPath)
	listener, err := net.Listen("unix", r.Workspace.SocketPath)
	if err != nil {
		return err
	}
	defer func() {
		_ = listener.Close()
		_ = os.Remove(r.Workspace.SocketPath)
	}()
	if err := os.Chmod(r.Workspace.SocketPath, 0600); err != nil {
		return err
	}
	r.listener = listener
	r.history.limit = 256 * 1024

	cmd := exec.CommandContext(ctx, r.Executable, r.UIArgs...)
	cmd.Dir = r.Workspace.CWD
	master, err := pty.Start(cmd)
	if err != nil {
		return err
	}
	defer master.Close()
	r.master = master

	r.Workspace.RunnerPID = os.Getpid()
	r.Workspace.State = StateLive
	if err := r.Store.Save(r.Workspace); err != nil {
		return err
	}

	childDone := make(chan error, 1)
	go func() {
		childDone <- cmd.Wait()
	}()
	go r.streamPTY()

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- r.serve(listener)
	}()

	select {
	case <-ctx.Done():
		_ = r.shutdown()
		return ctx.Err()
	case err := <-childDone:
		_ = r.shutdown()
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		return nil
	case err := <-serveDone:
		_ = r.shutdown()
		return err
	}
}

func (r *RunnerServer) serve(listener net.Listener) error {
	for {
		conn, err := listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go r.handleConn(conn)
	}
}

func (r *RunnerServer) handleConn(conn net.Conn) {
	reader := bufio.NewReader(conn)
	var request controlRequest
	line, err := reader.ReadSlice('\n')
	if err != nil || json.Unmarshal(line, &request) != nil {
		_ = conn.Close()
		return
	}
	switch request.Type {
	case "status":
		_ = json.NewEncoder(conn).Encode(controlResponse{OK: true, State: StateLive, RunnerPID: os.Getpid()})
		_ = conn.Close()
	case "stop":
		_ = json.NewEncoder(conn).Encode(controlResponse{OK: true, State: StateStopped, RunnerPID: os.Getpid()})
		_ = conn.Close()
		_ = r.shutdown()
	case "resize":
		err := r.resize(request.Rows, request.Cols)
		response := controlResponse{OK: err == nil, State: StateLive, RunnerPID: os.Getpid()}
		if err != nil {
			response.Error = err.Error()
		}
		_ = json.NewEncoder(conn).Encode(response)
		_ = conn.Close()
	case "attach":
		r.attach(conn, reader)
	default:
		_ = json.NewEncoder(conn).Encode(controlResponse{OK: false, Error: fmt.Sprintf("unknown control request %q", request.Type)})
		_ = conn.Close()
	}
}

func (r *RunnerServer) attach(conn net.Conn, reader *bufio.Reader) {
	r.attachMu.Lock()
	if r.attached != nil {
		_ = r.attached.Close()
	}
	// Serialize replay with history append and publication of this client.
	_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	_, err := conn.Write(append([]byte("\033[?1049h\033[?2004h"), r.history.Snapshot()...))
	_ = conn.SetWriteDeadline(time.Time{})
	if err != nil {
		r.attachMu.Unlock()
		_ = conn.Close()
		return
	}
	r.attached = conn
	r.attachMu.Unlock()

	r.workspaceMu.Lock()
	r.Workspace.LastAttachedAt = nowUTC()
	r.Workspace.State = StateLive
	_ = r.Store.Save(r.Workspace)
	r.workspaceMu.Unlock()

	go func(current net.Conn) {
		defer current.Close()
		buf := make([]byte, 32*1024)
		for {
			n, err := reader.Read(buf)
			if n > 0 {
				r.masterMu.Lock()
				master := r.master
				r.masterMu.Unlock()
				if master != nil {
					_, _ = master.Write(buf[:n])
				}
			}
			if err != nil {
				r.attachMu.Lock()
				if r.attached == current {
					r.attached = nil
				}
				r.attachMu.Unlock()
				return
			}
		}
	}(conn)
}

func (r *RunnerServer) streamPTY() {
	buf := make([]byte, 32*1024)
	for {
		r.masterMu.Lock()
		master := r.master
		r.masterMu.Unlock()
		if master == nil {
			return
		}
		n, err := master.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			r.attachMu.Lock()
			r.history.Append(chunk)
			current := r.attached
			r.attachMu.Unlock()
			if current != nil {
				_, _ = current.Write(chunk)
			}
		}
		if err != nil {
			return
		}
	}
}

func (r *RunnerServer) resize(rows, cols int) error {
	r.masterMu.Lock()
	defer r.masterMu.Unlock()
	if r.master == nil || rows <= 0 || cols <= 0 {
		return nil
	}
	return pty.Setsize(r.master, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})
}

func (r *RunnerServer) shutdown() error {
	r.listenerMu.Lock()
	if r.listener != nil {
		_ = r.listener.Close()
		r.listener = nil
	}
	r.listenerMu.Unlock()

	r.attachMu.Lock()
	if r.attached != nil {
		_ = r.attached.Close()
		r.attached = nil
	}
	r.attachMu.Unlock()

	r.masterMu.Lock()
	if r.master != nil {
		_ = r.master.Close()
		r.master = nil
	}
	r.masterMu.Unlock()
	r.workspaceMu.Lock()
	defer r.workspaceMu.Unlock()
	r.Workspace.State = StateStopped
	return r.Store.Save(r.Workspace)
}

func filepathDir(path string) string {
	dir := "."
	if value := filepath.Dir(path); value != "" {
		dir = value
	}
	return dir
}

func nowUTC() time.Time {
	return time.Now().UTC()
}
