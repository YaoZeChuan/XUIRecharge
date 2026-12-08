package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
)

type ClientResetPlanSettings struct {
	ClientResetPlan
	Enabled   bool `json:"enabled"`
	SortOrder int  `json:"sortOrder"`
}

type ClientResetPlanInput struct {
	Name           string  `json:"name"`
	TrafficGB      float64 `json:"trafficGB"`
	PointsCost     int     `json:"pointsCost"`
	DurationMonths int     `json:"durationMonths"`
	Enabled        bool    `json:"enabled"`
	SortOrder      int     `json:"sortOrder"`
	Version        int64   `json:"version"`
}

func scanClientResetPlan(row interface{ Scan(...any) error }) (ClientResetPlanSettings, error) {
	var plan ClientResetPlanSettings
	var enabled int
	err := row.Scan(&plan.Code, &plan.Name, &plan.TrafficBytes, &plan.PointsCost, &plan.DurationMonths, &enabled, &plan.SortOrder, &plan.Version)
	plan.Enabled = enabled == 1
	return plan, err
}

func (a *App) ListClientResetPlans(ctx context.Context, includeDisabled bool) ([]ClientResetPlanSettings, error) {
	query := `SELECT code,name,traffic_bytes,points_cost,duration_months,enabled,sort_order,version FROM client_reset_plans`
	if !includeDisabled {
		query += ` WHERE enabled=1`
	}
	query += ` ORDER BY sort_order,created_at,code`
	rows, err := a.DB.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ClientResetPlanSettings{}
	for rows.Next() {
		plan, err := scanClientResetPlan(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, plan)
	}
	return items, rows.Err()
}

func (a *App) activeClientResetPlan(ctx context.Context, code string) (ClientResetPlanSettings, error) {
	return scanClientResetPlan(a.DB.QueryRowContext(ctx, `SELECT code,name,traffic_bytes,points_cost,duration_months,enabled,sort_order,version FROM client_reset_plans WHERE code=? AND enabled=1`, code))
}

func (a *App) SaveClientResetPlan(ctx context.Context, adminID int64, ip, code string, input ClientResetPlanInput) (ClientResetPlanSettings, error) {
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len([]rune(input.Name)) > 80 {
		return ClientResetPlanSettings{}, errors.New("套餐名称需为 1 至 80 个字符")
	}
	maxTrafficGB := min(a.Cfg.Recharge.MaxTrafficGBPerOrder, int64(8_388_607))
	hundredths := math.Round(input.TrafficGB * 100)
	if math.IsNaN(input.TrafficGB) || math.IsInf(input.TrafficGB, 0) || hundredths < 1 || input.TrafficGB > float64(maxTrafficGB) || math.Abs(input.TrafficGB*100-hundredths) > 0.0000001 {
		return ClientResetPlanSettings{}, fmt.Errorf("流量额度需为 0.01 至 %d GiB，最多保留两位小数", maxTrafficGB)
	}
	quotaBytes := int64(math.Round(hundredths * float64(gib) / 100))
	if input.PointsCost < 1 || input.PointsCost > 1_000_000_000 {
		return ClientResetPlanSettings{}, errors.New("支付积分需为 1 至 1000000000 的整数")
	}
	if input.DurationMonths < 1 || input.DurationMonths > 120 {
		return ClientResetPlanSettings{}, errors.New("有效期需为 1 至 120 个月")
	}
	if input.SortOrder < -100000 || input.SortOrder > 100000 {
		return ClientResetPlanSettings{}, errors.New("排序值需为 -100000 至 100000 的整数")
	}
	code = strings.TrimSpace(code)
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return ClientResetPlanSettings{}, err
	}
	defer tx.Rollback()
	var before *ClientResetPlanSettings
	action := "client_reset_plan.create"
	now := a.nowMS()
	if code == "" {
		var raw [16]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return ClientResetPlanSettings{}, err
		}
		code = "p-" + hex.EncodeToString(raw[:])
		_, err = tx.ExecContext(ctx, `INSERT INTO client_reset_plans(code,name,traffic_bytes,points_cost,duration_months,enabled,sort_order,version,created_at,updated_at) VALUES(?,?,?,?,?,?,?,1,?,?)`, code, input.Name, quotaBytes, input.PointsCost, input.DurationMonths, boolInt(input.Enabled), input.SortOrder, now, now)
	} else {
		action = "client_reset_plan.update"
		old, readErr := scanClientResetPlan(tx.QueryRowContext(ctx, `SELECT code,name,traffic_bytes,points_cost,duration_months,enabled,sort_order,version FROM client_reset_plans WHERE code=?`, code))
		if errors.Is(readErr, sql.ErrNoRows) {
			return ClientResetPlanSettings{}, errors.New("套餐不存在，请刷新后重试")
		}
		if readErr != nil {
			return ClientResetPlanSettings{}, readErr
		}
		if input.Version < 1 || input.Version != old.Version {
			return ClientResetPlanSettings{}, errors.New("套餐已被修改，请刷新后重试")
		}
		before = &old
		var result sql.Result
		result, err = tx.ExecContext(ctx, `UPDATE client_reset_plans SET name=?,traffic_bytes=?,points_cost=?,duration_months=?,enabled=?,sort_order=?,version=version+1,updated_at=? WHERE code=? AND version=?`, input.Name, quotaBytes, input.PointsCost, input.DurationMonths, boolInt(input.Enabled), input.SortOrder, now, code, input.Version)
		if err == nil {
			var changed int64
			changed, err = result.RowsAffected()
			if err == nil && changed != 1 {
				return ClientResetPlanSettings{}, errors.New("套餐已被修改，请刷新后重试")
			}
		}
	}
	if err != nil {
		return ClientResetPlanSettings{}, err
	}
	after, err := scanClientResetPlan(tx.QueryRowContext(ctx, `SELECT code,name,traffic_bytes,points_cost,duration_months,enabled,sort_order,version FROM client_reset_plans WHERE code=?`, code))
	if err != nil {
		return ClientResetPlanSettings{}, err
	}
	details, err := json.Marshal(map[string]any{"before": before, "after": after})
	if err != nil {
		return ClientResetPlanSettings{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit_logs(admin_id,action,target_type,target_id,ip,details,created_at) VALUES(?,?,?,?,?,?,?)`, adminID, action, "client_reset_plan", code, ip, string(details), now); err != nil {
		return ClientResetPlanSettings{}, err
	}
	if err := tx.Commit(); err != nil {
		return ClientResetPlanSettings{}, err
	}
	return after, nil
}
