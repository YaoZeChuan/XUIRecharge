package service

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"xui-recharge/internal/ldc"
	"xui-recharge/internal/panel"
)

func TestManageClientResetPlans(t *testing.T) {
	ctx := context.Background()
	app, db, _ := testApp(t)
	plans, err := app.ListClientResetPlans(ctx, false)
	if err != nil || len(plans) != 3 || plans[0].Code != "100g" || plans[0].Version != 1 {
		t.Fatalf("default plans: %#v %v", plans, err)
	}
	input := ClientResetPlanInput{Name: "自定义套餐", TrafficGB: 50, PointsCost: 25, DurationMonths: 2, Enabled: true, SortOrder: 5}
	created, err := app.SaveClientResetPlan(ctx, 1, "127.0.0.1", "", input)
	if err != nil || created.Code == "" || created.TrafficBytes != 50*gib || created.Version != 1 {
		t.Fatalf("created: %#v %v", created, err)
	}
	input.Name, input.Enabled, input.Version = "已停用套餐", false, created.Version
	updated, err := app.SaveClientResetPlan(ctx, 1, "127.0.0.1", created.Code, input)
	if err != nil || updated.Enabled || updated.Version != 2 {
		t.Fatalf("updated: %#v %v", updated, err)
	}
	if _, err := app.SaveClientResetPlan(ctx, 1, "127.0.0.1", created.Code, input); err == nil {
		t.Fatal("stale edit accepted")
	}
	public, err := app.ListClientResetPlans(ctx, false)
	if err != nil || len(public) != 3 {
		t.Fatalf("disabled plan exposed: %#v %v", public, err)
	}
	all, err := app.ListClientResetPlans(ctx, true)
	if err != nil || len(all) != 4 || all[0].Code != created.Code {
		t.Fatalf("admin listing: %#v %v", all, err)
	}
	var auditCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE target_type='client_reset_plan' AND target_id=?`, created.Code).Scan(&auditCount); err != nil || auditCount != 2 {
		t.Fatalf("audit records = %d, %v", auditCount, err)
	}
	for _, invalid := range []ClientResetPlanInput{
		{Name: "x", TrafficGB: 0, PointsCost: 10, DurationMonths: 1},
		{Name: "x", TrafficGB: 0.005, PointsCost: 10, DurationMonths: 1},
		{Name: "x", TrafficGB: float64(app.Cfg.Recharge.MaxTrafficGBPerOrder) + 1, PointsCost: 10, DurationMonths: 1},
		{Name: "x", TrafficGB: 1, PointsCost: 0, DurationMonths: 1},
		{Name: "x", TrafficGB: 1, PointsCost: 10, DurationMonths: 0},
	} {
		if _, err := app.SaveClientResetPlan(ctx, 1, "", "", invalid); err == nil {
			t.Fatalf("invalid plan accepted: %#v", invalid)
		}
	}
	fractional, err := app.SaveClientResetPlan(ctx, 1, "", "", ClientResetPlanInput{Name: "半 GiB", TrafficGB: 0.5, PointsCost: 1, DurationMonths: 1, Enabled: true})
	if err != nil || fractional.TrafficBytes != gib/2 {
		t.Fatalf("fractional quota = %#v, %v", fractional, err)
	}
}

func testPaymentGateway(t *testing.T, app *App) *[]string {
	t.Helper()
	var amounts []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/epay/pay/submit.php" {
			t.Errorf("unexpected LDC path: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
			return
		}
		amounts = append(amounts, r.Form.Get("money"))
		_, _ = fmt.Fprint(w, `{"code":1,"url":"https://credit.linux.do/paying?test=1"}`)
	}))
	t.Cleanup(server.Close)
	previous := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = previous })
	client, err := ldc.New(server.URL, "https://example.test", "test-client", "test-secret", base64.StdEncoding.EncodeToString(make([]byte, ed25519.SeedSize)))
	if err != nil {
		t.Fatal(err)
	}
	app.LDC = client
	return &amounts
}

func TestCheckoutUsesConfirmedVersionAndPreservesOrderSnapshot(t *testing.T) {
	ctx := context.Background()
	app, db, mock := testApp(t)
	amounts := testPaymentGateway(t, app)
	input := ClientResetPlanInput{Name: "50 GiB", TrafficGB: 50, PointsCost: 25, DurationMonths: 2, Enabled: true}
	plan, err := app.SaveClientResetPlan(ctx, 1, "", "", input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.CreateClientResetCheckout(ctx, "user001-sub", plan.Code, "stale-key", plan.Version+1); !errors.Is(err, ErrClientResetRejected) || !strings.Contains(err.Error(), "套餐已变更") {
		t.Fatalf("stale checkout = %v", err)
	}
	order, err := app.CreateClientResetCheckout(ctx, "user001-sub", plan.Code, "valid-key", plan.Version)
	if err != nil {
		t.Fatal(err)
	}
	if order.Plan.TrafficBytes != 50*gib || order.Plan.PointsCost != 25 || order.Plan.DurationMonths != 2 || order.PaymentURL == "" || len(*amounts) != 1 || (*amounts)[0] != "25.00" {
		t.Fatalf("wrong order snapshot: %#v, payments %#v", order, *amounts)
	}
	input.Name, input.TrafficGB, input.PointsCost, input.DurationMonths, input.Enabled, input.Version = "新版套餐", 80, 99, 3, false, plan.Version
	if _, err := app.SaveClientResetPlan(ctx, 1, "", plan.Code, input); err != nil {
		t.Fatal(err)
	}
	retry, err := app.CreateClientResetCheckout(ctx, "user001-sub", plan.Code, "valid-key", 0)
	if err != nil || retry.OrderNo != order.OrderNo || retry.Plan.PointsCost != 25 || retry.Plan.TrafficBytes != 50*gib || len(*amounts) != 1 {
		t.Fatalf("existing order did not retain snapshot: %#v %v", retry, err)
	}
	if _, err := app.CreateClientResetCheckout(ctx, "expired-demo-sub", plan.Code, "new-key", plan.Version); !errors.Is(err, ErrClientResetRejected) {
		t.Fatalf("disabled plan checkout: %v", err)
	}
	if _, err := db.Exec(`UPDATE client_reset_orders SET payment_status='SUCCESS',status='PAYMENT_CONFIRMED' WHERE order_no=?`, order.OrderNo); err != nil {
		t.Fatal(err)
	}
	result, err := app.ApplyPaidClientReset(ctx, order.OrderNo)
	if err != nil || result.Status != "SUCCESS" || result.Plan.PointsCost != 25 {
		t.Fatalf("apply existing order: %#v %v", result, err)
	}
	client, err := mock.GetClient(ctx, "user001")
	if err != nil || client.TotalBytes != 50*gib {
		t.Fatalf("panel did not use original quota: %#v %v", client, err)
	}
}

type planChangeDuringCheckout struct {
	panel.ClientAPI
	app  *App
	plan ClientResetPlanSettings
}

func (p *planChangeDuringCheckout) ValidateSetQuota(ctx context.Context, _ panel.Client, _, _ bool) error {
	_, err := p.app.SaveClientResetPlan(ctx, 1, "", p.plan.Code, ClientResetPlanInput{Name: p.plan.Name, TrafficGB: 200, PointsCost: 200, DurationMonths: 1, Enabled: true, Version: p.plan.Version})
	return err
}

func TestCheckoutRejectsPlanChangedDuringValidation(t *testing.T) {
	ctx := context.Background()
	app, db, mock := testApp(t)
	app.LDC = &ldc.Client{}
	plans, err := app.ListClientResetPlans(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	app.Panel = &planChangeDuringCheckout{ClientAPI: mock, app: app, plan: plans[0]}
	_, err = app.CreateClientResetCheckout(ctx, "user001-sub", plans[0].Code, "race-key", plans[0].Version)
	if !errors.Is(err, ErrClientResetRejected) || !strings.Contains(err.Error(), "套餐已变更") {
		t.Fatalf("race checkout = %v", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM client_reset_orders`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("stale checkout created order: %d %v", count, err)
	}
}

func TestCancelledOrderManualPaymentConfirmationRemainsInReview(t *testing.T) {
	ctx := context.Background()
	app, db, mock := testApp(t)
	before, err := mock.GetClient(ctx, "user001")
	if err != nil {
		t.Fatal(err)
	}
	orderNo := "C20261208T120000-TESTCANCELLEDORDER"
	_, err = db.Exec(`INSERT INTO client_reset_orders(order_no,request_key,client_email,plan_code,plan_name,duration_days,duration_months,traffic_bytes,points_cost,payment_status,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,'PENDING','CANCELLED',?,?)`, orderNo, "cancelled-key", "user001", "100g", "100 GB", 0, 1, 100*gib, 100, app.nowMS(), app.nowMS())
	if err != nil {
		t.Fatal(err)
	}
	if err := app.AdminConfirmClientResetPayment(ctx, 1, "127.0.0.1", orderNo, "ldc-test-trade", "已核对 LDC 收款"); err != nil {
		t.Fatal(err)
	}
	order, err := app.clientResetOrder(ctx, orderNo)
	if err != nil || order.Status != "REVIEW_REQUIRED" || order.PaymentStatus != "SUCCESS" || !strings.Contains(order.ErrorMessage, "此前已取消") {
		t.Fatalf("cancelled order confirmation: %#v, %v", order, err)
	}
	after, err := mock.GetClient(ctx, "user001")
	if err != nil || after.TotalBytes != before.TotalBytes || after.ExpiryMS != before.ExpiryMS {
		t.Fatalf("cancelled order unexpectedly altered panel client: %#v, %v", after, err)
	}
}
