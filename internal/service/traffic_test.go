package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"xui-recharge/internal/panel"
)

type trafficTestPanel struct {
	panel.ClientAPI
	clients            []panel.Client
	inbounds           []panel.InboundTraffic
	clientErr, nodeErr error
}

func (p *trafficTestPanel) ListClients(context.Context) ([]panel.Client, error) {
	return p.clients, p.clientErr
}
func (p *trafficTestPanel) ListInboundTraffic(context.Context) ([]panel.InboundTraffic, error) {
	return p.inbounds, p.nodeErr
}

func TestTrafficReportSamplesRankingsAndResets(t *testing.T) {
	ctx := context.Background()
	app, _, mock := testApp(t)
	app.Cfg.Server.Timezone = "Asia/Shanghai"
	now := time.Date(2026, 12, 7, 15, 58, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	fake := &trafficTestPanel{ClientAPI: mock, clients: []panel.Client{
		{Email: "alpha", UploadBytes: 100, DownloadBytes: 200, HasTrafficBreakdown: true},
		{Email: "beta", UploadBytes: 50, DownloadBytes: 50, HasTrafficBreakdown: true},
	}, inbounds: []panel.InboundTraffic{
		{ID: "1", NodeID: "a", NodeName: "节点 A", UploadBytes: 1000, DownloadBytes: 2000},
		{ID: "2", NodeID: "a", NodeName: "节点 A", UploadBytes: 100, DownloadBytes: 200},
		{ID: "3", NodeID: "b", NodeName: "节点 B", UploadBytes: 100, DownloadBytes: 100},
	}}
	app.Panel = fake
	if err := app.CollectTraffic(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	fake.clients[0].UploadBytes, fake.clients[0].DownloadBytes = 110, 220
	fake.clients[1].UploadBytes, fake.clients[1].DownloadBytes = 54, 58
	fake.inbounds[0].UploadBytes, fake.inbounds[0].DownloadBytes = 1030, 2040
	fake.inbounds[1].UploadBytes, fake.inbounds[1].DownloadBytes = 105, 206
	fake.inbounds[2].UploadBytes, fake.inbounds[2].DownloadBytes = 110, 120
	if err := app.CollectTraffic(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute) // midnight in Shanghai
	fake.clients[0].UploadBytes, fake.clients[0].DownloadBytes = 2, 3
	fake.clients[1].UploadBytes, fake.clients[1].DownloadBytes = 60, 68
	fake.inbounds[0].UploadBytes, fake.inbounds[0].DownloadBytes, fake.inbounds[0].ResetMarker = 2000, 3000, 123
	fake.inbounds[1].UploadBytes, fake.inbounds[1].DownloadBytes = 110, 210
	if err := app.CollectTraffic(ctx); err != nil {
		t.Fatal(err)
	}
	report, err := app.TrafficReport(ctx, "2026-12-07", "2026-12-08")
	if err != nil {
		t.Fatal(err)
	}
	assertRanks := func(label string, got []TrafficRank, names []string, totals []int64) {
		t.Helper()
		if len(got) != len(names) {
			t.Fatalf("%s got %#v", label, got)
		}
		for i := range names {
			if got[i].Name != names[i] || got[i].TotalBytes != totals[i] {
				t.Fatalf("%s got %#v", label, got)
			}
		}
	}
	assertRanks("days", report.Days, []string{"2026-12-07", "2026-12-08"}, []int64{42, 21})
	clientRanks := func(items []TrafficClientRank) []TrafficRank {
		var result []TrafficRank
		for _, item := range items {
			result = append(result, item.TrafficRank)
		}
		return result
	}
	assertRanks("clients", clientRanks(report.Clients), []string{"alpha", "beta"}, []int64{35, 28})
	assertRanks("nodes", report.Nodes, []string{"节点 A", "节点 B"}, []int64{2020, 30})
	if !report.ClientStatus.LastAttemptOK || report.ClientStatus.FirstSampleAt == 0 || report.NodeStatus.LastSuccessAt != now.UnixMilli() {
		t.Fatalf("bad collection status: %#v", report)
	}
	filtered, err := app.TrafficReport(ctx, "2026-12-08", "2026-12-08")
	if err != nil {
		t.Fatal(err)
	}
	assertRanks("filtered clients", clientRanks(filtered.Clients), []string{"beta", "alpha"}, []int64{16, 5})
	if _, err := app.TrafficReport(ctx, "2026-02-30", "2026-12-08"); err == nil {
		t.Fatal("invalid date accepted")
	}
}

func TestNodeTrafficDoesNotRecountCountersWhenMarkerChanges(t *testing.T) {
	ctx := context.Background()
	app, db, _ := testApp(t)
	app.Cfg.Server.Timezone = "UTC"
	app.Now = func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }
	sample := trafficSample{id: "1", owner: "node-a", name: "A", up: 1000, down: 2000, reset: 5}
	save := func() {
		t.Helper()
		if err := app.saveTrafficSamples(ctx, nodeTrafficSource, []trafficSample{sample}, true, false); err != nil {
			t.Fatal(err)
		}
	}
	save()
	// A changed timestamp with increasing counters must add only the increase.
	sample.up, sample.down, sample.reset = 1010, 2020, 6
	save()
	// A transient decrease without a reset marker must not be counted again.
	sample.up, sample.down = 1005, 2024
	save()
	var storedUp int64
	if err := db.QueryRow(`SELECT upload_bytes FROM traffic_snapshots WHERE source=? AND entity_id='1'`, nodeTrafficSource).Scan(&storedUp); err != nil || storedUp != 1010 {
		t.Fatalf("node high-water mark = %d, %v", storedUp, err)
	}
	sample.up, sample.down = 1015, 2026
	save()
	// A decrease accompanied by a new reset marker starts a new counter.
	sample.up, sample.down, sample.reset = 2, 3, 7
	save()
	sample.up, sample.down = 7, 8
	save()
	report, err := app.TrafficReport(ctx, "2026-12-08", "2026-12-08")
	if err != nil || len(report.Nodes) != 1 || report.Nodes[0].UploadBytes != 22 || report.Nodes[0].DownloadBytes != 34 {
		t.Fatalf("node traffic after marker changes: %#v, %v", report.Nodes, err)
	}
}

func TestLegacyNodeTrafficIsPreservedButExcluded(t *testing.T) {
	ctx := context.Background()
	app, db, mock := testApp(t)
	app.Cfg.Server.Timezone = "UTC"
	app.Now = func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }
	legacy := trafficSample{id: "1", owner: "node-a", name: "A", up: 1000, down: 2000, reset: 1}
	if err := app.saveTrafficSamples(ctx, "node", []trafficSample{legacy}, true, false); err != nil {
		t.Fatal(err)
	}
	legacy.up, legacy.down, legacy.reset = 1010, 2020, 2
	if err := app.saveTrafficSamples(ctx, "node", []trafficSample{legacy}, true, false); err != nil {
		t.Fatal(err)
	}
	fake := &trafficTestPanel{ClientAPI: mock, inbounds: []panel.InboundTraffic{{ID: "1", NodeID: "node-a", NodeName: "A", UploadBytes: 1010, DownloadBytes: 2020, ResetMarker: 2}}}
	app.Panel = fake
	if err := app.CollectTraffic(ctx); err != nil {
		t.Fatal(err)
	}
	report, err := app.TrafficReport(ctx, "", "")
	if err != nil || !report.HasLegacyNodeData || len(report.Nodes) != 1 || report.Nodes[0].TotalBytes != 0 {
		t.Fatalf("legacy traffic displayed: %#v, %v", report, err)
	}
	fake.inbounds[0].UploadBytes += 4
	fake.inbounds[0].DownloadBytes += 6
	if err := app.CollectTraffic(ctx); err != nil {
		t.Fatal(err)
	}
	report, err = app.TrafficReport(ctx, "", "")
	if err != nil || report.Nodes[0].TotalBytes != 10 {
		t.Fatalf("new node traffic = %#v, %v", report.Nodes, err)
	}
	var oldBytes int64
	if err := db.QueryRow(`SELECT SUM(upload_bytes+download_bytes) FROM traffic_daily WHERE source='node'`).Scan(&oldBytes); err != nil || oldBytes != 3030 {
		t.Fatalf("legacy data was changed: %d, %v", oldBytes, err)
	}
}

func TestTrafficCollectionFailuresAreIndependentAndMissingClientsRebaseline(t *testing.T) {
	ctx := context.Background()
	app, _, mock := testApp(t)
	app.Cfg.Server.Timezone = "UTC"
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	fake := &trafficTestPanel{ClientAPI: mock, clients: []panel.Client{{Email: "alpha", UploadBytes: 100, DownloadBytes: 100, HasTrafficBreakdown: true}}, inbounds: []panel.InboundTraffic{{ID: "1", NodeID: "a", NodeName: "A", UploadBytes: 5, DownloadBytes: 5}}}
	app.Panel = fake
	if err := app.CollectTraffic(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	fake.clientErr = errors.New("unavailable")
	fake.inbounds[0].UploadBytes = 15
	if err := app.CollectTraffic(ctx); err == nil {
		t.Fatal("expected client collection error")
	}
	report, err := app.TrafficReport(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if report.ClientStatus.LastAttemptOK || !report.NodeStatus.LastAttemptOK || report.Nodes[0].TotalBytes != 10 {
		t.Fatalf("source failure affected another source: %#v", report)
	}
	fake.clientErr = nil
	fake.clients = nil
	if err := app.CollectTraffic(ctx); err != nil {
		t.Fatal(err)
	}
	fake.clients = []panel.Client{{Email: "alpha", UploadBytes: 500, DownloadBytes: 500, HasTrafficBreakdown: true}}
	if err := app.CollectTraffic(ctx); err != nil {
		t.Fatal(err)
	}
	report, err = app.TrafficReport(ctx, "", "")
	if err != nil || len(report.Clients) != 1 || report.Clients[0].TotalBytes != 0 {
		t.Fatalf("recreated client should be rebaselined: %#v %v", report.Clients, err)
	}
}

func TestTrafficResetSnapshotsPreserveBothSides(t *testing.T) {
	ctx := context.Background()
	app, _, _ := testApp(t)
	app.Cfg.Server.Timezone = "UTC"
	app.Now = func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }
	client := panel.Client{Email: "alpha", UploadBytes: 100, DownloadBytes: 200, HasTrafficBreakdown: true}
	app.saveResetTrafficSample(ctx, client, false)
	client.UploadBytes, client.DownloadBytes = 140, 250
	app.saveResetTrafficSample(ctx, client, false)
	client.UploadBytes, client.DownloadBytes = 2, 4
	app.saveResetTrafficSample(ctx, client, true)
	client.UploadBytes, client.DownloadBytes = 5, 10
	app.saveResetTrafficSample(ctx, client, false)
	report, err := app.TrafficReport(ctx, "", "")
	if err != nil || len(report.Clients) != 1 || report.Clients[0].UploadBytes != 45 || report.Clients[0].DownloadBytes != 60 {
		t.Fatalf("reset traffic = %#v, err=%v", report.Clients, err)
	}
}

func TestTrafficClientRemainingQuotaAndTime(t *testing.T) {
	ctx := context.Background()
	app, _, mock := testApp(t)
	app.Cfg.Server.Timezone = "UTC"
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	fake := &trafficTestPanel{ClientAPI: mock, clients: []panel.Client{
		{Email: "limited", TotalBytes: 1000, UploadBytes: 100, DownloadBytes: 50, ExpiryMS: now.Add(25 * time.Hour).UnixMilli(), HasTrafficBreakdown: true},
		{Email: "expired", TotalBytes: 100, UploadBytes: 80, DownloadBytes: 30, ExpiryMS: now.Add(-time.Second).UnixMilli(), HasTrafficBreakdown: true},
		{Email: "unlimited", TotalBytes: 0, ExpiryMS: 0, HasTrafficBreakdown: true},
		{Email: "special", TotalBytes: 20, ExpiryMS: -1, HasTrafficBreakdown: true},
	}}
	app.Panel = fake
	if err := app.CollectTraffic(ctx); err != nil {
		t.Fatal(err)
	}
	getRanks := func() map[string]TrafficClientRank {
		t.Helper()
		report, err := app.TrafficReport(ctx, "2026-12-08", "2026-12-08")
		if err != nil {
			t.Fatal(err)
		}
		result := make(map[string]TrafficClientRank)
		for _, item := range report.Clients {
			result[item.Name] = item
		}
		return result
	}
	ranks := getRanks()
	limited := ranks["limited"]
	if limited.RemainingBytes == nil || *limited.RemainingBytes != 850 || limited.RemainingDays == nil || *limited.RemainingDays != 2 || limited.DetailsSampledAt != now.UnixMilli() {
		t.Fatalf("limited = %#v", limited)
	}
	expired := ranks["expired"]
	if expired.RemainingBytes == nil || *expired.RemainingBytes != 0 || expired.RemainingDays == nil || *expired.RemainingDays != 0 {
		t.Fatalf("expired = %#v", expired)
	}
	unlimited := ranks["unlimited"]
	if !unlimited.UnlimitedTraffic || !unlimited.UnlimitedExpiry || unlimited.RemainingBytes != nil || unlimited.RemainingDays != nil {
		t.Fatalf("unlimited = %#v", unlimited)
	}
	special := ranks["special"]
	if !special.SpecialExpiry || special.RemainingDays != nil || special.RemainingBytes == nil || *special.RemainingBytes != 20 {
		t.Fatalf("special = %#v", special)
	}
	now = now.Add(3 * time.Hour)
	limited = getRanks()["limited"]
	if limited.RemainingDays == nil || *limited.RemainingDays != 1 {
		t.Fatalf("remaining days did not update with time: %#v", limited)
	}
	fake.clients = fake.clients[1:]
	if err := app.CollectTraffic(ctx); err != nil {
		t.Fatal(err)
	}
	limited = getRanks()["limited"]
	if limited.RemainingBytes != nil || limited.RemainingDays != nil || limited.UnlimitedTraffic || limited.UnlimitedExpiry || limited.DetailsSampledAt != 0 {
		t.Fatalf("deleted client's details should be unknown: %#v", limited)
	}
}

type blockingTrafficPanel struct {
	*trafficTestPanel
	started, release chan struct{}
}

func (p *blockingTrafficPanel) ListClients(ctx context.Context) ([]panel.Client, error) {
	close(p.started)
	select {
	case <-p.release:
		return p.clients, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestTrafficCollectionDiscardsReadOverlappingReset(t *testing.T) {
	app, _, mock := testApp(t)
	app.Cfg.Server.Timezone = "UTC"
	ctx := context.Background()
	if err := app.saveTrafficSamples(ctx, "client", []trafficSample{{id: "alpha", owner: "alpha", name: "alpha", up: 100, down: 100}}, true, false); err != nil {
		t.Fatal(err)
	}
	fake := &blockingTrafficPanel{trafficTestPanel: &trafficTestPanel{ClientAPI: mock, clients: []panel.Client{{Email: "alpha", UploadBytes: 500, DownloadBytes: 500, HasTrafficBreakdown: true}}}, started: make(chan struct{}), release: make(chan struct{})}
	app.Panel = fake
	done := make(chan error, 1)
	go func() { done <- app.CollectTraffic(ctx) }()
	select {
	case <-fake.started:
	case <-time.After(5 * time.Second):
		t.Fatal("collection did not start")
	}
	// A reset can acquire the lock while the panel read is blocked.
	app.trafficMu.Lock()
	app.trafficEpoch++
	app.trafficMu.Unlock()
	close(fake.release)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("stale sample was accepted")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("collection did not complete")
	}
	report, err := app.TrafficReport(ctx, "", "")
	if err != nil || len(report.Clients) != 1 || report.Clients[0].TotalBytes != 0 || report.ClientStatus.LastAttemptOK {
		t.Fatalf("stale sample changed report: %#v %v", report, err)
	}
}
