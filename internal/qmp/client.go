package qmp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"time"
)

// Client communicates with a QEMU instance over its QMP Unix domain socket.
type Client struct {
	mu      sync.Mutex
	conn    net.Conn
	scanner *bufio.Scanner
}

type qmpCommand struct {
	Execute   string `json:"execute"`
	Arguments any    `json:"arguments,omitempty"`
}

type qmpResponse struct {
	Return json.RawMessage `json:"return,omitempty"`
	Error  *struct {
		Class string `json:"class"`
		Desc  string `json:"desc"`
	} `json:"error,omitempty"`
	Event string `json:"event,omitempty"`
}

// Dial connects to a QMP Unix socket and negotiates qmp_capabilities.
func Dial(ctx context.Context, sockPath string) (*Client, error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("qmp dial %s: %w", sockPath, err)
	}

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	c := &Client{conn: conn, scanner: scanner}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	}

	// Read QMP greeting banner.
	if !c.scanner.Scan() {
		_ = conn.Close()
		if err := c.scanner.Err(); err != nil {
			return nil, fmt.Errorf("qmp greeting: %w", err)
		}
		return nil, fmt.Errorf("qmp greeting: unexpected EOF")
	}

	if _, err := c.executeLocked("qmp_capabilities", nil); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("qmp_capabilities: %w", err)
	}
	_ = conn.SetDeadline(time.Time{})
	return c, nil
}

// Close closes the underlying QMP socket.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

// Execute sends a QMP command and waits for its return/error, skipping async events.
func (c *Client) Execute(ctx context.Context, command string, args any) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if deadline, ok := ctx.Deadline(); ok {
		_ = c.conn.SetDeadline(deadline)
	} else {
		_ = c.conn.SetDeadline(time.Now().Add(30 * time.Second))
	}
	defer func() { _ = c.conn.SetDeadline(time.Time{}) }()

	return c.executeLocked(command, args)
}

func (c *Client) executeLocked(command string, args any) (json.RawMessage, error) {
	payload, err := json.Marshal(qmpCommand{Execute: command, Arguments: args})
	if err != nil {
		return nil, err
	}
	payload = append(payload, '\n')
	if _, err := c.conn.Write(payload); err != nil {
		return nil, fmt.Errorf("qmp write %s: %w", command, err)
	}

	for c.scanner.Scan() {
		line := c.scanner.Bytes()
		var resp qmpResponse
		if err := json.Unmarshal(line, &resp); err != nil {
			continue
		}
		if resp.Event != "" {
			continue
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("qmp %s error (%s): %s", command, resp.Error.Class, resp.Error.Desc)
		}
		return resp.Return, nil
	}
	if err := c.scanner.Err(); err != nil {
		return nil, fmt.Errorf("qmp read %s: %w", command, err)
	}
	return nil, fmt.Errorf("qmp read %s: EOF", command)
}

// HumanMonitor runs an HMP command via QMP human-monitor-command (e.g. savevm).
func (c *Client) HumanMonitor(ctx context.Context, cmdLine string) (string, error) {
	raw, err := c.Execute(ctx, "human-monitor-command", map[string]any{
		"command-line": cmdLine,
	})
	if err != nil {
		return "", err
	}
	var out string
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return out, nil
}

// Stop freezes guest CPUs. RAM and the QEMU process stay resident.
func (c *Client) Stop(ctx context.Context) error {
	_, err := c.Execute(ctx, "stop", nil)
	return err
}

// Continue resumes a VM that was frozen with Stop. This is the millisecond path.
func (c *Client) Continue(ctx context.Context) error {
	_, err := c.Execute(ctx, "cont", nil)
	return err
}

// SaveVM pauses the VM and saves an internal qcow2 snapshot under tag.
func (c *Client) SaveVM(ctx context.Context, tag string) error {
	if _, err := c.Execute(ctx, "stop", nil); err != nil {
		return err
	}
	out, err := c.HumanMonitor(ctx, fmt.Sprintf("savevm %s", tag))
	if err != nil {
		return err
	}
	if out != "" {
		return fmt.Errorf("savevm %s output: %s", tag, out)
	}
	return nil
}

// Screendump captures the current QEMU display to a PPM file.
func (c *Client) Screendump(ctx context.Context, filename string) error {
	_, err := c.Execute(ctx, "screendump", map[string]any{
		"filename": filename,
	})
	return err
}

// BalloonMB requests the guest virtio-balloon driver to adjust target memory in MiB.
func (c *Client) BalloonMB(ctx context.Context, megabytes int) error {
	_, err := c.Execute(ctx, "balloon", map[string]any{
		"value": int64(megabytes) * 1024 * 1024,
	})
	return err
}

// Quit terminates the QEMU process cleanly via QMP.
func (c *Client) Quit(ctx context.Context) error {
	_, err := c.Execute(ctx, "quit", nil)
	return err
}
