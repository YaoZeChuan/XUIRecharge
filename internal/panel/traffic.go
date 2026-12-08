package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// InboundTraffic contains the panel's inbound counters and their physical node.
// Inbound counters and client counters are separate measurements, not additive.
type InboundTraffic struct {
	ID            string
	NodeID        string
	NodeName      string
	UploadBytes   int64
	DownloadBytes int64
	ResetMarker   int64
}

type TrafficAPI interface {
	ListInboundTraffic(context.Context) ([]InboundTraffic, error)
}

// Sampling is frequent; omit response and credential logs for these reads.
func (a *API) getTrafficJSON(ctx context.Context, path string, target any) error {
	return a.requestJSONWithLogging(ctx, "GET", path, nil, target, false)
}

func (a *API) ListTrafficClients(ctx context.Context) ([]Client, error) {
	var result envelope
	if err := a.getTrafficJSON(ctx, "panel/api/clients/list", &result); err != nil {
		return nil, err
	}
	if !result.Success {
		return nil, errors.New("panel client list unavailable")
	}
	var rows []map[string]json.RawMessage
	if len(result.Object) == 0 || json.Unmarshal(result.Object, &rows) != nil {
		return nil, errors.New("invalid panel client list")
	}
	clients := make([]Client, 0, len(rows))
	for _, fields := range rows {
		client, err := decodeClientPayload(fields, "")
		if err != nil {
			return nil, err
		}
		// A null traffic record is the panel's representation of no counter row.
		if raw, ok := fields["traffic"]; ok && string(raw) == "null" {
			client.HasTrafficBreakdown = true
		}
		clients = append(clients, client)
	}
	return clients, nil
}

func (a *API) ListInboundTraffic(ctx context.Context) ([]InboundTraffic, error) {
	var nodesResult, inboundsResult envelope
	if err := a.getTrafficJSON(ctx, "panel/api/nodes/list", &nodesResult); err != nil {
		return nil, fmt.Errorf("read panel nodes: %w", err)
	}
	if !nodesResult.Success {
		return nil, errors.New("panel node list unavailable")
	}
	var nodes []struct {
		ID     int64  `json:"id"`
		GUID   string `json:"guid"`
		Name   string `json:"name"`
		Remark string `json:"remark"`
	}
	if err := json.Unmarshal(nodesResult.Object, &nodes); err != nil || len(nodesResult.Object) == 0 {
		return nil, errors.New("invalid panel node list")
	}
	type nodeIdentity struct{ id, name string }
	byGUID, byID := map[string]nodeIdentity{}, map[int64]nodeIdentity{}
	for _, node := range nodes {
		guid := strings.TrimSpace(node.GUID)
		name := strings.TrimSpace(node.Name)
		if name == "" {
			name = strings.TrimSpace(node.Remark)
		}
		if name == "" {
			name = guid
		}
		identity := nodeIdentity{name: name}
		if guid != "" {
			identity.id = "guid:" + guid
		} else if node.ID > 0 {
			identity.id = "id:" + strconv.FormatInt(node.ID, 10)
		}
		if identity.name == "" {
			identity.name = "节点 " + strconv.FormatInt(node.ID, 10)
		}
		if guid != "" {
			byGUID[guid] = identity
		}
		if node.ID > 0 {
			byID[node.ID] = identity
		}
	}
	if err := a.getTrafficJSON(ctx, "panel/api/inbounds/list/slim", &inboundsResult); err != nil {
		var status *HTTPStatusError
		if !errors.As(err, &status) || status.StatusCode != 404 {
			return nil, fmt.Errorf("read panel inbounds: %w", err)
		}
		if err = a.getTrafficJSON(ctx, "panel/api/inbounds/list", &inboundsResult); err != nil {
			return nil, fmt.Errorf("read panel inbounds: %w", err)
		}
	}
	if !inboundsResult.Success {
		return nil, errors.New("panel inbound list unavailable")
	}
	var rows []struct {
		ID          int64  `json:"id"`
		NodeID      *int64 `json:"nodeId"`
		OriginGUID  string `json:"originNodeGuid"`
		Up          *int64 `json:"up"`
		Down        *int64 `json:"down"`
		ResetMarker int64  `json:"lastTrafficResetTime"`
	}
	if err := json.Unmarshal(inboundsResult.Object, &rows); err != nil || len(inboundsResult.Object) == 0 {
		return nil, errors.New("invalid panel inbound list")
	}
	unknownOrigins := map[string]bool{}
	for _, row := range rows {
		guid := strings.TrimSpace(row.OriginGUID)
		if guid != "" && byGUID[guid].id == "" {
			unknownOrigins[guid] = true
		}
	}
	masterGUID := a.masterGUIDForTraffic(ctx, unknownOrigins)
	result := make([]InboundTraffic, 0, len(rows))
	seen := map[int64]bool{}
	for _, row := range rows {
		if row.ID <= 0 || seen[row.ID] || row.Up == nil || row.Down == nil || *row.Up < 0 || *row.Down < 0 {
			return nil, errors.New("invalid panel inbound traffic counters")
		}
		seen[row.ID] = true
		identity := nodeIdentity{id: "local", name: "主面板"}
		guid := strings.TrimSpace(row.OriginGUID)
		if guid != "" && guid == masterGUID {
			identity = nodeIdentity{id: "local", name: "主面板"}
		} else if guid != "" {
			identity = byGUID[guid]
			if identity.id == "" {
				identity = nodeIdentity{id: "guid:" + guid, name: "节点 " + guid}
			}
		} else if row.NodeID != nil && *row.NodeID > 0 {
			identity = byID[*row.NodeID]
			if identity.id == "" {
				identity = nodeIdentity{id: "id:" + strconv.FormatInt(*row.NodeID, 10), name: "节点 " + strconv.FormatInt(*row.NodeID, 10)}
			}
		}
		result = append(result, InboundTraffic{ID: strconv.FormatInt(row.ID, 10), NodeID: identity.id, NodeName: identity.name, UploadBytes: *row.Up, DownloadBytes: *row.Down, ResetMarker: row.ResetMarker})
	}
	return result, nil
}

// The master may report its own GUID on local inbounds, although it is not in
// the node list. Failure to read status leaves other node statistics usable.
func (a *API) masterGUIDForTraffic(ctx context.Context, unknownOrigins map[string]bool) string {
	if len(unknownOrigins) == 0 {
		return ""
	}
	a.trafficMasterMu.RLock()
	cached := a.trafficMasterGUID
	a.trafficMasterMu.RUnlock()
	if cached != "" && unknownOrigins[cached] {
		return cached
	}
	var result envelope
	if err := a.getTrafficJSON(ctx, "panel/api/server/status", &result); err != nil || !result.Success {
		return cached
	}
	var status struct {
		PanelGUID string `json:"panelGuid"`
	}
	if err := json.Unmarshal(result.Object, &status); err != nil || strings.TrimSpace(status.PanelGUID) == "" {
		return cached
	}
	cached = strings.TrimSpace(status.PanelGUID)
	a.trafficMasterMu.Lock()
	a.trafficMasterGUID = cached
	a.trafficMasterMu.Unlock()
	return cached
}

// The mock does not model per-inbound counters; do not invent node traffic.
func (m *Mock) ListInboundTraffic(context.Context) ([]InboundTraffic, error) {
	return []InboundTraffic{}, nil
}
