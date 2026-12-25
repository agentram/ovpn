package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"xraykeeper/internal/app/dto"
	"xraykeeper/internal/haproxy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/probequeue"
)

// telemetryNodeTimeout covers one SSH connection on a slow link and the agent's answers.
const telemetryNodeTimeout = 12 * time.Second

// Telemetry batches each server's users. Private agent fields are projected here.
func (d *deskControl) Telemetry(ctx context.Context, presenceOnly bool) ([]dto.ServerLive, error) {
	snap, _, err := d.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	servers := []model.Server{}
	for _, server := range snap.Servers {
		if server.Enabled {
			servers = append(servers, server)
		}
	}
	rows := make([]dto.ServerLive, len(servers))
	var wg sync.WaitGroup
	gate := make(chan struct{}, 4)
	for i, server := range servers {
		wg.Add(1)
		go func(i int, server model.Server) {
			defer wg.Done()
			select {
			case gate <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-gate }()
			target := operations.Target{ID: fmt.Sprintf("node-%d", server.ID), Name: server.Name}
			row := dto.ServerLive{ServerID: target.ID, State: "unknown", Users: []dto.UserLive{}}
			for _, user := range snap.Users {
				if user.ServerID == server.ID {
					row.Users = append(row.Users, dto.UserLive{ServerID: target.ID, Username: user.Username, PresenceCode: "PRESENCE_UNAVAILABLE"})
				}
			}
			nodeCtx, cancel := context.WithTimeout(ctx, telemetryNodeTimeout)
			defer cancel()
			a, err := d.instance(nodeCtx, target, "server.status")
			if err != nil {
				row.Code = "AGENT_UNAVAILABLE"
				rows[i] = row
				return
			}
			defer a.store.Close()
			paths := []string{"/users/online"}
			if !presenceOnly {
				paths = append(paths, "/health", "/users/status", "/stats/profiles")
				if server.IsProxy() {
					paths = append(paths, "/ha/status")
				}
			}
			urls := make([]string, len(paths))
			for i, path := range paths {
				urls[i] = a.agentURL(path)
			}
			replies := map[string]agentReply{}
			for i, reply := range a.getRemoteAgentAll(server, 5, urls...) {
				replies[paths[i]] = reply
			}
			if !presenceOnly {
				if server.IsProxy() {
					ha := haproxy.Unknown("AGENT_UPDATE_REQUIRED")
					if reply := replies["/ha/status"]; reply.err == nil {
						if json.Unmarshal(reply.body, &ha) != nil {
							ha = haproxy.Unknown("HA_METRICS_INVALID")
						}
					}
					row.HA = &ha
				}
				if replies["/health"].err == nil {
					row.ProfileUsage = profileUsageLive(replies["/stats/profiles"])
				}
				collectedAt := ""
				var coreReachable *bool
				if reply := replies["/health"]; reply.err == nil {
					var health struct {
						LastCollectAt    string `json:"last_collect_at"`
						XrayAPIReachable *bool  `json:"xray_api_reachable"`
					}
					if json.Unmarshal(reply.body, &health) == nil {
						collectedAt = health.LastCollectAt
						coreReachable = health.XrayAPIReachable
					}
				}
				var status model.UserStatusResponse
				users := replies["/users/status"]
				if users.err == nil && json.Unmarshal(users.body, &status) == nil && status.Time != "" {
					row.CheckedAt = status.Time
					if coreReachable != nil {
						if *coreReachable {
							row.State = "online"
						} else {
							row.State = "failed"
							row.Code = "XRAY_UNAVAILABLE"
						}
					}
					for i := range row.Users {
						for _, user := range status.Users {
							if user.Username != row.Users[i].Username {
								continue
							}
							live := &row.Users[i]
							used, quota, remaining := user.Window30DUsageByte, user.Window30DQuotaByte, user.Window30DQuotaByte-user.Window30DUsageByte
							if remaining < 0 {
								remaining = 0
							}
							live.TrafficAt = collectedAt
							if collectedAt != "" && (user.TrafficKnown || user.HasRuntimeIdentity) {
								live.UsedBytes = &used
							}
							if user.QuotaPolicyKnown || user.HasRuntimeIdentity {
								live.QuotaEnabled = &user.QuotaEnabled
							}
							live.BlockedByQuota = &user.BlockedByQuota
							live.RuntimeApplied = &user.HasRuntimeIdentity
							if user.QuotaEnabled && (user.QuotaPolicyKnown || user.HasRuntimeIdentity) {
								live.QuotaBytes = &quota
								if collectedAt != "" && (user.TrafficKnown || user.HasRuntimeIdentity) {
									live.RemainingBytes = &remaining
								}
							}
						}
					}
				} else {
					row.Code = "AGENT_UNAVAILABLE"
					row.State = "unreachable"
					row.CheckedAt = time.Now().UTC().Format(time.RFC3339)
				}
			}
			var presence model.UserPresence
			users := replies["/users/online"]
			if users.err == nil && json.Unmarshal(users.body, &presence) == nil {
				online := map[string]bool{}
				for _, email := range presence.Online {
					online[email] = true
				}
				for i := range row.Users {
					live := &row.Users[i]
					if !presence.Supported {
						live.PresenceCode = "AGENT_UPDATE_REQUIRED"
						continue
					}
					for _, user := range snap.Users {
						if user.ServerID == server.ID && user.Username == live.Username {
							if probequeue.Shared.Masked(user.UUID) {
								live.PresenceCode = "CHECK_IN_PROGRESS"
								continue
							}
							value := online[user.Email]
							live.Connected = &value
							live.PresenceAt = presence.SampledAt
							live.PresenceCode = ""
							break
						}
					}
				}
			}
			rows[i] = row
		}(i, server)
	}
	wg.Wait()
	return rows, nil
}

// profileUsageLive projects the agent's per-profile report for Desk.
func profileUsageLive(reply agentReply) *dto.ProfileUsageLive {
	var report model.ProfileUsageReport
	err := reply.err
	if err == nil {
		err = json.Unmarshal(reply.body, &report)
	}
	if err != nil {
		return &dto.ProfileUsageLive{Code: profileUsageCode(err), Profiles: []dto.ProfileUsage{}}
	}
	live := &dto.ProfileUsageLive{Date: report.Date, ConnectionsAvailable: report.ConnectionsAvailable, Profiles: make([]dto.ProfileUsage, 0, len(report.Profiles))}
	for _, p := range report.Profiles {
		live.Profiles = append(live.Profiles, dto.ProfileUsage{Profile: p.Profile, InboundTag: p.InboundTag,
			UplinkBytes: p.UplinkBytes, DownlinkBytes: p.DownlinkBytes, TotalUplinkBytes: p.TotalUplinkBytes, TotalDownlinkBytes: p.TotalDownlinkBytes,
			AcceptedConnections: p.AcceptedConnections, BlockedConnections: p.BlockedConnections, ActiveUsers: p.ActiveUsers})
	}
	return live
}
