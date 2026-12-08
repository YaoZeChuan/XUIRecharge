package panel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTrafficReadMapsPhysicalNodesAndNullClientCounters(t *testing.T) {
	statusReads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/panel/api/clients/list":
			_, _ = w.Write([]byte(`{"success":true,"obj":[{"email":"alice","expiryTime":1,"totalGB":1,"traffic":{"up":3,"down":4}},{"email":"new","expiryTime":1,"totalGB":1,"traffic":null}]}`))
		case "/panel/api/nodes/list":
			_, _ = w.Write([]byte(`{"success":true,"obj":[{"id":2,"guid":"g1","name":"edge"},{"id":0,"guid":"deep","name":"deep-node"}]}`))
		case "/panel/api/inbounds/list/slim":
			_, _ = w.Write([]byte(`{"success":true,"obj":[{"id":1,"nodeId":null,"originNodeGuid":"","up":1,"down":2},{"id":2,"nodeId":2,"up":3,"down":4},{"id":3,"nodeId":2,"originNodeGuid":"deep","up":5,"down":6,"lastTrafficResetTime":9},{"id":4,"nodeId":77,"up":7,"down":8},{"id":5,"originNodeGuid":"master-guid","up":1,"down":2},{"id":6,"originNodeGuid":"unknown-guid","up":1,"down":2}]}`))
		case "/panel/api/server/status":
			statusReads++
			_, _ = w.Write([]byte(`{"success":true,"obj":{"panelGuid":"master-guid"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	api, err := NewAPI(server.URL, "token", 2*time.Second, true)
	if err != nil {
		t.Fatal(err)
	}
	clients, err := api.ListTrafficClients(context.Background())
	if err != nil || len(clients) != 2 || !clients[1].HasTrafficBreakdown || clients[0].UploadBytes != 3 {
		t.Fatalf("clients = %#v, err=%v", clients, err)
	}
	inbounds, err := api.ListInboundTraffic(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := []string{"local", "guid:g1", "guid:deep", "id:77", "local", "guid:unknown-guid"}
	wantNames := []string{"主面板", "edge", "deep-node", "节点 77", "主面板", "节点 unknown-guid"}
	if len(inbounds) != len(wantIDs) {
		t.Fatalf("inbounds = %#v", inbounds)
	}
	for i := range inbounds {
		if inbounds[i].NodeID != wantIDs[i] || inbounds[i].NodeName != wantNames[i] {
			t.Fatalf("inbound %d = %#v", i, inbounds[i])
		}
	}
	if inbounds[2].ResetMarker != 9 {
		t.Fatalf("reset marker = %d", inbounds[2].ResetMarker)
	}
	if _, err := api.ListInboundTraffic(context.Background()); err != nil || statusReads != 1 {
		t.Fatalf("master GUID cache: calls=%d, err=%v", statusReads, err)
	}
}

func TestTrafficReadStillWorksWhenMasterStatusUnavailable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/panel/api/nodes/list":
			_, _ = w.Write([]byte(`{"success":true,"obj":[]}`))
		case "/panel/api/inbounds/list/slim":
			_, _ = w.Write([]byte(`{"success":true,"obj":[{"id":1,"originNodeGuid":"unknown","up":5,"down":7}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	api, err := NewAPI(server.URL, "token", 2*time.Second, true)
	if err != nil {
		t.Fatal(err)
	}
	items, err := api.ListInboundTraffic(context.Background())
	if err != nil || len(items) != 1 || items[0].NodeID != "guid:unknown" {
		t.Fatalf("unknown node = %#v, err=%v", items, err)
	}
}

func TestTrafficReadUsesLegacyInboundListAndRejectsMissingCounters(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/panel/api/nodes/list":
			_, _ = w.Write([]byte(`{"success":true,"obj":null}`))
		case "/panel/api/inbounds/list/slim":
			http.NotFound(w, r)
		case "/panel/api/inbounds/list":
			_, _ = w.Write([]byte(`{"success":true,"obj":[{"id":1,"up":2}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	api, err := NewAPI(server.URL, "token", 2*time.Second, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.ListInboundTraffic(context.Background()); err == nil {
		t.Fatal("incomplete counters accepted")
	}
}
