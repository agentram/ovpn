package xrayapi

import (
	"context"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"

	handlercommand "github.com/xtls/xray-core/app/proxyman/command"
	statscommand "github.com/xtls/xray-core/app/stats/command"
	"github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/common/serial"
	"github.com/xtls/xray-core/proxy/hysteria/account"
	"github.com/xtls/xray-core/proxy/vless"
	"google.golang.org/protobuf/proto"
)

type Client struct {
	conn    *grpc.ClientConn
	stats   statscommand.StatsServiceClient
	handler handlercommand.HandlerServiceClient
}

const (
	defaultVLESSFlow = "xtls-rprx-vision"
	hysteria2Tag     = "hysteria2"
)

// New dials the Xray gRPC API at addr and waits for the connection to become ready.
func New(ctx context.Context, addr string) (*Client, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}
	if err := waitForReady(ctx, conn, 5*time.Second); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &Client{
		conn:    conn,
		stats:   statscommand.NewStatsServiceClient(conn),
		handler: handlercommand.NewHandlerServiceClient(conn),
	}, nil
}

// waitForReady blocks until the gRPC connection is ready or the timeout elapses.
func waitForReady(ctx context.Context, conn *grpc.ClientConn, timeout time.Duration) error {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	conn.Connect()
	for {
		state := conn.GetState()
		if state == connectivity.Ready {
			return nil
		}
		if !conn.WaitForStateChange(waitCtx, state) {
			return fmt.Errorf("xray gRPC connection timed out (last state: %s)", state)
		}
	}
}

// Close closes the gRPC connection.
func (c *Client) Close() error {
	if c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

// QueryStats returns Xray stat counters matching pattern, optionally resetting them.
func (c *Client) QueryStats(ctx context.Context, pattern string, reset bool) (map[string]int64, error) {
	resp, err := c.stats.QueryStats(ctx, &statscommand.QueryStatsRequest{
		Pattern: pattern,
		Reset_:  reset,
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(resp.Stat))
	for _, st := range resp.Stat {
		out[st.Name] = st.Value
	}
	return out, nil
}

// AddUser adds a client to a live inbound via the Handler service.
func (c *Client) AddUser(ctx context.Context, inboundTag, email, uuid string) error {
	// VLESS refuses a second user with the same email. Hysteria2 replaces the first one, and then a
	// removal no longer closes the connections that the first one opened. Unlike VLESS, it tells the
	// case of emails apart.
	if normalizeTag(inboundTag) == hysteria2Tag {
		resp, err := c.handler.GetInboundUsers(ctx, &handlercommand.GetInboundUserRequest{Tag: inboundTag, Email: email})
		if err != nil {
			return err
		}
		for _, user := range resp.GetUsers() {
			if user.GetEmail() == email {
				return fmt.Errorf("user %s already exists", email)
			}
		}
	}
	acc := accountForInbound(inboundTag, uuid)
	op := &handlercommand.AddUserOperation{
		User: &protocol.User{
			Email:   email,
			Level:   0,
			Account: serial.ToTypedMessage(acc),
		},
	}
	_, err := c.handler.AlterInbound(ctx, &handlercommand.AlterInboundRequest{
		Tag:       inboundTag,
		Operation: serial.ToTypedMessage(op),
	})
	return err
}

func normalizeTag(tag string) string { return strings.ToLower(strings.TrimSpace(tag)) }

// accountForInbound builds the account (for VLESS with the appropriate flow) for an inbound.
func accountForInbound(inboundTag, uuid string) proto.Message {
	if normalizeTag(inboundTag) == hysteria2Tag {
		return &account.Account{Auth: uuid}
	}
	acc := &vless.Account{Id: uuid}
	// Keep runtime adds aligned with the rendered profiles that use Vision.
	switch normalizeTag(inboundTag) {
	case "", "vless-reality", "vless-tcp-tls-selfsni-web", "vless-xhttp-vlessenc":
		acc.Flow = defaultVLESSFlow
	}
	return acc
}

// RemoveUser removes a client from a live inbound via the Handler service.
func (c *Client) RemoveUser(ctx context.Context, inboundTag, email string) error {
	op := &handlercommand.RemoveUserOperation{Email: email}
	_, err := c.handler.AlterInbound(ctx, &handlercommand.AlterInboundRequest{
		Tag:       inboundTag,
		Operation: serial.ToTypedMessage(op),
	})
	return err
}

type UserCounter struct {
	Email    string
	Uplink   int64
	Downlink int64
}

// ParseUserCounters folds raw `user>>>...` stat keys into per-user uplink/downlink counters.
func ParseUserCounters(stats map[string]int64) map[string]UserCounter {
	out := map[string]UserCounter{}
	for name, val := range stats {
		if !strings.HasPrefix(name, "user>>>") {
			continue
		}
		parts := strings.Split(name, ">>>")
		if len(parts) < 4 {
			continue
		}
		email := parts[1]
		dir := parts[3]
		entry := out[email]
		entry.Email = email
		switch dir {
		case "uplink":
			entry.Uplink = val
		case "downlink":
			entry.Downlink = val
		}
		out[email] = entry
	}
	return out
}

// InboundCounter is the cumulative traffic of one inbound.
type InboundCounter struct {
	Tag      string
	Uplink   int64
	Downlink int64
}

// ParseInboundCounters folds raw `inbound>>>...` stat keys into per-inbound counters. The
// internal API inbound is skipped: it carries no client traffic.
func ParseInboundCounters(stats map[string]int64) map[string]InboundCounter {
	out := map[string]InboundCounter{}
	for name, val := range stats {
		parts := strings.Split(name, ">>>")
		if len(parts) != 4 || parts[0] != "inbound" || parts[2] != "traffic" || parts[1] == "" || parts[1] == "api" {
			continue
		}
		entry := out[parts[1]]
		entry.Tag = parts[1]
		switch parts[3] {
		case "uplink":
			entry.Uplink = val
		case "downlink":
			entry.Downlink = val
		default:
			continue
		}
		out[parts[1]] = entry
	}
	return out
}

// EnsureAPIReachable dials the Xray API and closes it, returning an error when it is unreachable.
func EnsureAPIReachable(ctx context.Context, addr string) error {
	c, err := New(ctx, addr)
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.QueryStats(ctx, "", false)
	if err != nil {
		return fmt.Errorf("xray API not reachable: %w", err)
	}
	return nil
}

// OnlineUsers reads active user identifiers without fetching client IP addresses.
func (c *Client) OnlineUsers(ctx context.Context) ([]string, error) {
	response, err := c.stats.GetAllOnlineUsers(ctx, &statscommand.GetAllOnlineUsersRequest{})
	if err != nil {
		return nil, err
	}
	users := make([]string, 0, len(response.Users))
	for _, name := range response.Users {
		name = strings.TrimPrefix(name, "user>>>")
		name = strings.TrimSuffix(name, ">>>online")
		users = append(users, name)
	}
	return users, nil
}
