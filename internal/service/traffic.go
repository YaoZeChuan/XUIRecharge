package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"xui-recharge/internal/panel"
)

const trafficInterval = 5 * time.Minute

// Keep legacy node totals in the database, but start a separate series because
// the old reset-marker handling may have counted pre-existing traffic.
const nodeTrafficSource = "node_v2"

var ErrInvalidTrafficDates = errors.New("日期范围无效")

type trafficSample struct {
	id, owner, name string
	up, down, reset int64
	quota, expiry   int64
	detailsKnown    bool
}

type TrafficRank struct {
	Name          string `json:"name"`
	UploadBytes   int64  `json:"uploadBytes"`
	DownloadBytes int64  `json:"downloadBytes"`
	TotalBytes    int64  `json:"totalBytes"`
}

type TrafficClientRank struct {
	TrafficRank
	RemainingBytes   *int64 `json:"remainingBytes"`
	RemainingDays    *int64 `json:"remainingDays"`
	UnlimitedTraffic bool   `json:"unlimitedTraffic"`
	UnlimitedExpiry  bool   `json:"unlimitedExpiry"`
	SpecialExpiry    bool   `json:"specialExpiry"`
	DetailsSampledAt int64  `json:"detailsSampledAt"`
}

type TrafficStatus struct {
	FirstSampleAt int64 `json:"firstSampleAt"`
	LastSuccessAt int64 `json:"lastSuccessAt"`
	LastAttemptAt int64 `json:"lastAttemptAt"`
	LastAttemptOK bool  `json:"lastAttemptOk"`
}

type TrafficReport struct {
	Start             string              `json:"start"`
	End               string              `json:"end"`
	Timezone          string              `json:"timezone"`
	Days              []TrafficRank       `json:"days"`
	Nodes             []TrafficRank       `json:"nodes"`
	Clients           []TrafficClientRank `json:"clients"`
	ClientStatus      TrafficStatus       `json:"clientStatus"`
	NodeStatus        TrafficStatus       `json:"nodeStatus"`
	HasLegacyNodeData bool                `json:"hasLegacyNodeData"`
}

func (a *App) trafficLocation() *time.Location {
	loc, err := time.LoadLocation(a.Cfg.Server.Timezone)
	if err != nil {
		return time.UTC
	}
	return loc
}

func (a *App) RunTrafficCollector(ctx context.Context) {
	collect := func() {
		if err := a.CollectTraffic(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("traffic collection failed", "error", err)
		}
	}
	collect()
	ticker := time.NewTicker(trafficInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			collect()
		}
	}
}

// CollectTraffic discards a client read that overlaps a service reset. Network
// reads never hold the reset lock. Each source is collected independently.
func (a *App) CollectTraffic(ctx context.Context) error {
	a.trafficCollectMu.Lock()
	defer a.trafficCollectMu.Unlock()
	a.trafficMu.Lock()
	epoch := a.trafficEpoch
	a.trafficMu.Unlock()
	var errs []error
	var clients []panel.Client
	var err error
	if reader, ok := a.Panel.(interface {
		ListTrafficClients(context.Context) ([]panel.Client, error)
	}); ok {
		clients, err = reader.ListTrafficClients(ctx)
	} else {
		clients, err = a.Panel.ListClients(ctx)
	}
	var clientSamples []trafficSample
	if err == nil {
		seen := map[string]bool{}
		for _, client := range clients {
			if strings.TrimSpace(client.Email) == "" || seen[client.Email] || !client.HasTrafficBreakdown || client.UploadBytes < 0 || client.DownloadBytes < 0 {
				err = errors.New("panel returned incomplete or duplicate client traffic counters")
				break
			}
			seen[client.Email] = true
			clientSamples = append(clientSamples, clientTrafficSample(client))
		}
	}
	if err == nil {
		a.trafficMu.Lock()
		if epoch != a.trafficEpoch {
			err = errors.New("client traffic collection overlapped a reset")
		} else {
			err = a.saveTrafficSamples(ctx, "client", clientSamples, true, false)
		}
		a.trafficMu.Unlock()
	}
	if err != nil {
		_ = a.recordTrafficFailure(ctx, "client")
		errs = append(errs, fmt.Errorf("client traffic: %w", err))
	}

	provider, ok := a.Panel.(panel.TrafficAPI)
	var nodeSamples []trafficSample
	var nodeErr error
	if !ok {
		nodeErr = errors.New("panel does not support inbound traffic collection")
	} else {
		var inbounds []panel.InboundTraffic
		inbounds, nodeErr = provider.ListInboundTraffic(ctx)
		if nodeErr == nil {
			for _, in := range inbounds {
				nodeSamples = append(nodeSamples, trafficSample{id: in.ID, owner: in.NodeID, name: in.NodeName, up: in.UploadBytes, down: in.DownloadBytes, reset: in.ResetMarker})
			}
		}
	}
	if nodeErr == nil {
		nodeErr = a.saveTrafficSamples(ctx, nodeTrafficSource, nodeSamples, true, false)
	}
	if nodeErr != nil {
		_ = a.recordTrafficFailure(ctx, nodeTrafficSource)
		errs = append(errs, fmt.Errorf("node traffic: %w", nodeErr))
	}
	return errors.Join(errs...)
}

func (a *App) recordTrafficFailure(ctx context.Context, source string) error {
	_, err := a.DB.ExecContext(ctx, `INSERT INTO traffic_collection_status(source,last_attempt_at,last_attempt_ok) VALUES(?,?,0)
ON CONFLICT(source) DO UPDATE SET last_attempt_at=excluded.last_attempt_at,last_attempt_ok=0`, source, a.nowMS())
	return err
}

// New counters establish a baseline. Node reset markers alone do not prove
// counters were cleared, and an unexplained decrease keeps its high-water mark.
func (a *App) saveTrafficSamples(ctx context.Context, source string, samples []trafficSample, complete, forceReset bool) error {
	now := a.Now()
	day := now.In(a.trafficLocation()).Format("2006-01-02")
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	seen := make(map[string]bool, len(samples))
	for _, sample := range samples {
		if sample.id == "" || sample.owner == "" || seen[sample.id] || sample.up < 0 || sample.down < 0 || (sample.detailsKnown && sample.quota < 0) {
			return errors.New("invalid traffic sample")
		}
		seen[sample.id] = true
		var prevOwner string
		var prevUp, prevDown, prevReset int64
		err := tx.QueryRowContext(ctx, `SELECT owner_id,upload_bytes,download_bytes,reset_marker FROM traffic_snapshots WHERE source=? AND entity_id=?`, source, sample.id).Scan(&prevOwner, &prevUp, &prevDown, &prevReset)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var up, down int64
		storedUp, storedDown := sample.up, sample.down
		if err == nil && prevOwner == sample.owner {
			if source == nodeTrafficSource {
				markerChanged := sample.reset != 0 && sample.reset != prevReset
				if sample.up >= prevUp {
					up = sample.up - prevUp
				} else if markerChanged {
					up = sample.up
				} else {
					storedUp = prevUp
				}
				if sample.down >= prevDown {
					down = sample.down - prevDown
				} else if markerChanged {
					down = sample.down
				} else {
					storedDown = prevDown
				}
			} else {
				reset := forceReset || (sample.reset != 0 && sample.reset != prevReset)
				if reset || sample.up < prevUp {
					up = sample.up
				} else {
					up = sample.up - prevUp
				}
				if reset || sample.down < prevDown {
					down = sample.down
				} else {
					down = sample.down - prevDown
				}
			}
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO traffic_daily(source,day,owner_id,name,upload_bytes,download_bytes) VALUES(?,?,?,?,?,?)
ON CONFLICT(source,day,owner_id) DO UPDATE SET name=excluded.name,upload_bytes=traffic_daily.upload_bytes+excluded.upload_bytes,download_bytes=traffic_daily.download_bytes+excluded.download_bytes`, source, day, sample.owner, sample.name, up, down); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO traffic_snapshots(source,entity_id,owner_id,name,upload_bytes,download_bytes,reset_marker,sampled_at,client_quota_bytes,client_expiry_ms,client_details_known) VALUES(?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(source,entity_id) DO UPDATE SET owner_id=excluded.owner_id,name=excluded.name,upload_bytes=excluded.upload_bytes,download_bytes=excluded.download_bytes,reset_marker=excluded.reset_marker,sampled_at=excluded.sampled_at,client_quota_bytes=excluded.client_quota_bytes,client_expiry_ms=excluded.client_expiry_ms,client_details_known=excluded.client_details_known`, source, sample.id, sample.owner, sample.name, storedUp, storedDown, sample.reset, now.UnixMilli(), sample.quota, sample.expiry, sample.detailsKnown); err != nil {
			return err
		}
	}
	if complete {
		rows, err := tx.QueryContext(ctx, `SELECT entity_id FROM traffic_snapshots WHERE source=?`, source)
		if err != nil {
			return err
		}
		var removed []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			if !seen[id] {
				removed = append(removed, id)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, id := range removed {
			if _, err := tx.ExecContext(ctx, `DELETE FROM traffic_snapshots WHERE source=? AND entity_id=?`, source, id); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO traffic_collection_status(source,first_sample_at,last_success_at,last_attempt_at,last_attempt_ok) VALUES(?,?,?,?,1)
ON CONFLICT(source) DO UPDATE SET first_sample_at=CASE WHEN first_sample_at=0 THEN excluded.first_sample_at ELSE first_sample_at END,last_success_at=excluded.last_success_at,last_attempt_at=excluded.last_attempt_at,last_attempt_ok=1`, source, now.UnixMilli(), now.UnixMilli(), now.UnixMilli()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func clientTrafficSample(client panel.Client) trafficSample {
	return trafficSample{id: client.Email, owner: client.Email, name: client.Email, up: client.UploadBytes, down: client.DownloadBytes, quota: client.TotalBytes, expiry: client.ExpiryMS, detailsKnown: true}
}

// Called under trafficMu around a service-initiated reset.
func (a *App) saveResetTrafficSample(ctx context.Context, client panel.Client, forceReset bool) {
	if !client.HasTrafficBreakdown || client.Email == "" || client.UploadBytes < 0 || client.DownloadBytes < 0 {
		return
	}
	err := a.saveTrafficSamples(ctx, "client", []trafficSample{clientTrafficSample(client)}, false, forceReset)
	if err != nil {
		slog.Warn("save traffic around client reset", "error", err)
	}
}

func (a *App) TrafficReport(ctx context.Context, start, end string) (TrafficReport, error) {
	loc := a.trafficLocation()
	today := a.Now().In(loc)
	if end == "" {
		end = today.Format("2006-01-02")
	}
	if start == "" {
		start = today.AddDate(0, 0, -29).Format("2006-01-02")
	}
	startDate, startErr := time.ParseInLocation("2006-01-02", start, loc)
	endDate, endErr := time.ParseInLocation("2006-01-02", end, loc)
	if startErr != nil || endErr != nil || startDate.After(endDate) {
		return TrafficReport{}, ErrInvalidTrafficDates
	}
	report := TrafficReport{Start: start, End: end, Timezone: loc.String(), Days: []TrafficRank{}, Nodes: []TrafficRank{}, Clients: []TrafficClientRank{}}
	tx, err := a.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	readRanks := func(query string, args ...any) ([]TrafficRank, error) {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		result := []TrafficRank{}
		for rows.Next() {
			var item TrafficRank
			if err := rows.Scan(&item.Name, &item.UploadBytes, &item.DownloadBytes); err != nil {
				return nil, err
			}
			item.TotalBytes = item.UploadBytes + item.DownloadBytes
			result = append(result, item)
		}
		return result, rows.Err()
	}
	report.Days, err = readRanks(`SELECT day,SUM(upload_bytes),SUM(download_bytes) FROM traffic_daily WHERE source='client' AND day BETWEEN ? AND ? GROUP BY day ORDER BY SUM(upload_bytes)+SUM(download_bytes) DESC,day DESC`, start, end)
	if err != nil {
		return report, err
	}
	// Pick the latest recorded name for each stable node identity.
	rankSQL := `SELECT (SELECT t2.name FROM traffic_daily t2 WHERE t2.source=t.source AND t2.owner_id=t.owner_id ORDER BY t2.day DESC LIMIT 1),SUM(t.upload_bytes),SUM(t.download_bytes) FROM traffic_daily t WHERE t.source=? AND t.day BETWEEN ? AND ? GROUP BY t.owner_id ORDER BY SUM(t.upload_bytes)+SUM(t.download_bytes) DESC,t.owner_id`
	report.Nodes, err = readRanks(rankSQL, nodeTrafficSource, start, end)
	if err != nil {
		return report, err
	}
	rows, err := tx.QueryContext(ctx, `WITH ranked AS (
  SELECT owner_id,SUM(upload_bytes) AS up,SUM(download_bytes) AS down
  FROM traffic_daily WHERE source='client' AND day BETWEEN ? AND ? GROUP BY owner_id
)
SELECT (SELECT name FROM traffic_daily WHERE source='client' AND owner_id=r.owner_id ORDER BY day DESC LIMIT 1),
  r.up,r.down,s.client_quota_bytes,s.client_expiry_ms,s.upload_bytes,s.download_bytes,s.sampled_at,s.client_details_known
FROM ranked r LEFT JOIN traffic_snapshots s ON s.source='client' AND s.entity_id=r.owner_id
ORDER BY r.up+r.down DESC,r.owner_id`, start, end)
	if err != nil {
		return report, err
	}
	nowMS := a.nowMS()
	for rows.Next() {
		var item TrafficClientRank
		var quota, expiry, currentUp, currentDown, sampledAt, known sql.NullInt64
		if err := rows.Scan(&item.Name, &item.UploadBytes, &item.DownloadBytes, &quota, &expiry, &currentUp, &currentDown, &sampledAt, &known); err != nil {
			rows.Close()
			return report, err
		}
		item.TotalBytes = item.UploadBytes + item.DownloadBytes
		if known.Valid && known.Int64 == 1 && quota.Valid && expiry.Valid && currentUp.Valid && currentDown.Valid {
			item.DetailsSampledAt = sampledAt.Int64
			if quota.Int64 == 0 {
				item.UnlimitedTraffic = true
			} else {
				remaining := int64(0)
				if currentUp.Int64 < quota.Int64 && currentDown.Int64 < quota.Int64-currentUp.Int64 {
					remaining = quota.Int64 - currentUp.Int64 - currentDown.Int64
				}
				item.RemainingBytes = &remaining
			}
			switch {
			case expiry.Int64 == 0:
				item.UnlimitedExpiry = true
			case expiry.Int64 < 0:
				item.SpecialExpiry = true
			default:
				var days int64
				if expiry.Int64 > nowMS {
					remainingMS := expiry.Int64 - nowMS
					dayMS := int64(24 * time.Hour / time.Millisecond)
					days = remainingMS / dayMS
					if remainingMS%dayMS != 0 {
						days++
					}
				}
				item.RemainingDays = &days
			}
		}
		report.Clients = append(report.Clients, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return report, err
	}
	if err := rows.Close(); err != nil {
		return report, err
	}
	readStatus := func(source string, status *TrafficStatus) error {
		var ok int
		err := tx.QueryRowContext(ctx, `SELECT first_sample_at,last_success_at,last_attempt_at,last_attempt_ok FROM traffic_collection_status WHERE source=?`, source).Scan(&status.FirstSampleAt, &status.LastSuccessAt, &status.LastAttemptAt, &ok)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		status.LastAttemptOK = ok == 1
		return err
	}
	if err = readStatus("client", &report.ClientStatus); err != nil {
		return report, err
	}
	if err = readStatus(nodeTrafficSource, &report.NodeStatus); err != nil {
		return report, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM traffic_daily WHERE source='node' LIMIT 1)`).Scan(&report.HasLegacyNodeData); err != nil {
		return report, err
	}
	return report, tx.Commit()
}
