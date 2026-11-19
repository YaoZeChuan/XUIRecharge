package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"xui-recharge/internal/ldc"
	"xui-recharge/internal/panel"
)

type ClientResetPanelVerification struct {
	Expected        Snapshot `json:"expected"`
	Current         Snapshot `json:"current"`
	MatchesExpected bool     `json:"matchesExpected"`
	Mismatches      []string `json:"mismatches"`
	CheckedAt       int64    `json:"checkedAt"`
}

func (a *App) VerifyClientResetPanel(ctx context.Context, orderNo string) (ClientResetPanelVerification, error) {
	order, err := a.clientResetOrder(ctx, strings.TrimSpace(orderNo))
	if err != nil || order.Status != "REVIEW_REQUIRED" {
		return ClientResetPanelVerification{}, errors.New("只有待核对订单可以读取面板状态")
	}
	if order.PaymentStatus != "SUCCESS" {
		return ClientResetPanelVerification{}, errors.New("只有已付款订单可以核验重置状态")
	}
	client, err := a.Panel.GetClient(ctx, order.ClientEmail)
	if err != nil || !strings.EqualFold(client.Email, order.ClientEmail) {
		return ClientResetPanelVerification{}, errors.New("无法读取面板客户端，订单仍保持待核对")
	}
	current := clientSnapshot(client)
	mismatches := clientResetExpectedMismatches(order.Expected, client)
	return ClientResetPanelVerification{
		Expected:        order.Expected,
		Current:         current,
		MatchesExpected: len(mismatches) == 0,
		Mismatches:      mismatches,
		CheckedAt:       a.nowMS(),
	}, nil
}

func (a *App) AdminConfirmClientResetPayment(ctx context.Context, adminID int64, ip, orderNo, tradeNo, note string) error {
	orderNo = strings.TrimSpace(orderNo)
	tradeNo = strings.TrimSpace(tradeNo)
	note = strings.TrimSpace(note)
	if tradeNo == "" || len(tradeNo) > 128 || len(note) == 0 || len(note) > 500 ||
		!strings.Contains(strings.ToLower(note), "ldc") || !strings.Contains(note, "收款") {
		return errors.New("请提供 LDC 交易号，并填写包含“LDC 收款”的核对说明")
	}
	order, err := a.clientResetOrder(ctx, orderNo)
	if err != nil || (order.Status != "PAYMENT_PENDING" && order.Status != "CANCELLED") || order.PaymentStatus != "PENDING" {
		return errors.New("只有等待付款或已取消但尚未收款的订单可以手动确认收款")
	}
	money := fmt.Sprintf("%d.00", order.Plan.PointsCost)
	newStatus := "PAYMENT_CONFIRMED"
	message := ""
	if order.Status == "CANCELLED" {
		newStatus = "REVIEW_REQUIRED"
		message = "管理员在 LDC 确认收款；该订单此前已取消，系统未自动执行重置，请管理员核对面板状态并决定完成或退款。"
	}
	now := a.nowMS()
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE client_reset_orders SET payment_status='SUCCESS',payment_trade_no=?,payment_money=?,status=?,error_message=?,payment_checked_at=?,updated_at=? WHERE order_no=? AND status=? AND payment_status='PENDING'`, tradeNo, money, newStatus, message, now, now, orderNo, order.Status)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		current, loadErr := a.clientResetOrder(ctx, orderNo)
		if loadErr == nil && current.PaymentStatus == "SUCCESS" {
			return nil
		}
		return errors.New("订单状态已变化，请刷新后重试")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit_logs(admin_id,action,target_type,target_id,ip,details,created_at) VALUES(?,?,?,?,?,?,?)`, adminID, "client_reset.confirm_payment", "client_reset_order", orderNo, ip, note+"；LDC交易号："+tradeNo, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if newStatus == "PAYMENT_CONFIRMED" {
		a.schedulePaidClientReset(orderNo)
	}
	return nil
}

func (a *App) AdminConfirmClientResetSuccess(ctx context.Context, adminID int64, ip, orderNo, note string, overrideMismatch bool) error {
	a.ldcMu.Lock()
	defer a.ldcMu.Unlock()
	note = strings.TrimSpace(note)
	if len(note) == 0 || len(note) > 500 {
		return errors.New("请填写 1 至 500 个字符的核对说明")
	}
	order, err := a.clientResetOrder(ctx, strings.TrimSpace(orderNo))
	if err != nil || order.Status != "REVIEW_REQUIRED" {
		return errors.New("只有待核对订单可以手动确认重置成功")
	}
	if order.PaymentStatus != "SUCCESS" {
		return errors.New("只有金额正确且已付款的订单可以确认重置成功")
	}
	client, err := a.Panel.GetClient(ctx, order.ClientEmail)
	if err != nil || !strings.EqualFold(client.Email, order.ClientEmail) {
		return errors.New("无法读取面板客户端，订单仍保持待核对")
	}
	mismatches := clientResetExpectedMismatches(order.Expected, client)
	if len(mismatches) > 0 && !overrideMismatch {
		return fmt.Errorf("当前面板状态未达到订单预期，不能确认重置成功：%s", strings.Join(mismatches, "；"))
	}
	action := "client_reset.confirm_applied"
	requestState := "MANUALLY_CONFIRMED"
	message := "管理员已核验面板状态与订单预期一致，手动确认重置成功。"
	if len(mismatches) > 0 {
		_, reason, hasReason := strings.Cut(note, "差异原因：")
		if !strings.Contains(note, "人工核验") || !strings.Contains(note, "重置已完成") || !hasReason || strings.TrimSpace(reason) == "" {
			return errors.New("面板状态与订单预期有差异时，请保留“人工核验”“重置已完成”，并填写“差异原因：”后的核对依据")
		}
		action = "client_reset.confirm_applied_override"
		requestState = "MANUALLY_CONFIRMED_WITH_DIFFERENCES"
		message = "管理员已人工核验并确认重置完成；确认时的面板状态与订单预期存在差异，详情见核验快照和审计记录。"
	}
	return a.finishAdminClientResetReview(ctx, adminID, ip, order, note, action, "SUCCESS", requestState, message, clientSnapshot(client), "SUCCESS", "SUCCESS")
}

func (a *App) AdminRefundClientReset(ctx context.Context, adminID int64, ip, orderNo, note string) error {
	note = strings.TrimSpace(note)
	if len(note) == 0 || len(note) > 500 {
		return errors.New("请填写 1 至 500 个字符的退款说明")
	}
	if a.LDC == nil {
		return errors.New("LDC 支付未配置，无法通过服务发起退款")
	}
	a.ldcMu.Lock()
	defer a.ldcMu.Unlock()

	order, err := a.clientResetOrder(ctx, strings.TrimSpace(orderNo))
	if err != nil {
		return errors.New("重置订单不存在")
	}
	if order.PaymentStatus != "SUCCESS" && order.PaymentStatus != "AMOUNT_MISMATCH" {
		return errors.New("订单当前没有可退款的已确认付款")
	}
	if order.PaymentTradeNo == "" {
		return errors.New("订单缺少 LDC 交易号，无法发起退款")
	}
	if _, err := ldc.MoneyCents(order.PaymentMoney); err != nil {
		return errors.New("订单缺少有效的实际付款金额，无法发起全额退款")
	}
	claim, err := a.DB.ExecContext(ctx, `UPDATE client_reset_orders SET payment_status='REFUNDING',updated_at=? WHERE order_no=? AND payment_status=?`, a.nowMS(), order.OrderNo, order.PaymentStatus)
	if err != nil {
		return err
	}
	claimed, err := claim.RowsAffected()
	if err != nil {
		return err
	}
	if claimed != 1 {
		return errors.New("订单支付状态已变化，请刷新后重试")
	}
	if err := a.LDC.Refund(ctx, order.PaymentTradeNo, order.PaymentMoney); err != nil {
		var uncertain *ldc.RefundOutcomeUnknownError
		if errors.As(err, &uncertain) {
			_, _ = a.DB.ExecContext(ctx, `UPDATE client_reset_orders SET payment_status='REFUND_UNCERTAIN',error_message=?,updated_at=? WHERE order_no=? AND payment_status='REFUNDING'`, "LDC 退款请求结果不确定；请在 LDC 核对后手动确认", a.nowMS(), order.OrderNo)
			_ = a.writeAudit(ctx, adminID, "client_reset.refund_uncertain", "client_reset_order", order.OrderNo, ip, note+"；"+safeError(err))
			return errors.New("LDC 退款结果不确定，请在 LDC 控制台核对退款状态后再确认")
		}
		_, _ = a.DB.ExecContext(ctx, `UPDATE client_reset_orders SET payment_status=?,error_message=?,updated_at=? WHERE order_no=? AND payment_status='REFUNDING'`, order.PaymentStatus, "LDC 退款失败："+safeError(err), a.nowMS(), order.OrderNo)
		_ = a.writeAudit(ctx, adminID, "client_reset.refund_failed", "client_reset_order", order.OrderNo, ip, note+"；"+safeError(err))
		return fmt.Errorf("LDC 退款失败：%w", err)
	}

	current, currentErr := a.Panel.GetClient(ctx, order.ClientEmail)
	unchanged := currentErr == nil && strings.EqualFold(current.Email, order.ClientEmail) && clientResetMatchesBefore(order.Before, current)
	status := "REVIEW_REQUIRED"
	message := "LDC 全额退款成功；订单仍需管理员核对面板状态。"
	requestState := "REFUNDED_PANEL_REVIEW"
	if unchanged {
		status = "FAILED"
		message = "LDC 全额退款成功；面板状态与操作前一致，客户可以重新提交。"
		requestState = "REFUNDED_NOT_APPLIED"
	}
	if err := a.finishAdminClientResetReview(ctx, adminID, ip, order, note, "client_reset.refund", status, requestState, message, clientSnapshotIfAvailable(current, currentErr), "REFUNDING", "REFUNDED"); err != nil {
		_, _ = a.DB.ExecContext(ctx, `UPDATE client_reset_orders SET payment_status='REFUND_UNCERTAIN',error_message=?,updated_at=? WHERE order_no=? AND payment_status='REFUNDING'`, "LDC 已退款，但本地状态保存失败；请管理员在 LDC 核验后确认", a.nowMS(), order.OrderNo)
		return errors.New("LDC 已退款，但本地订单状态保存失败；请管理员核对退款流水和订单")
	}
	return nil
}

func (a *App) AdminConfirmClientResetRefunded(ctx context.Context, adminID int64, ip, orderNo, note string) error {
	a.ldcMu.Lock()
	defer a.ldcMu.Unlock()
	note = strings.TrimSpace(note)
	if len(note) == 0 || len(note) > 500 || !strings.Contains(strings.ToLower(note), "ldc") || !strings.Contains(note, "退款") {
		return errors.New("请先在 LDC 核验已全额退款，并填写包含“LDC 退款”的核对说明")
	}
	order, err := a.clientResetOrder(ctx, strings.TrimSpace(orderNo))
	if err != nil || order.PaymentStatus != "REFUND_UNCERTAIN" {
		return errors.New("只有退款结果不确定的订单可以手动确认退款")
	}
	client, panelErr := a.Panel.GetClient(ctx, order.ClientEmail)
	unchanged := panelErr == nil && strings.EqualFold(client.Email, order.ClientEmail) && clientResetMatchesBefore(order.Before, client)
	status := "REVIEW_REQUIRED"
	message := "管理员已在 LDC 核验退款；面板状态仍需进一步核对。"
	requestState := "REFUND_MANUALLY_CONFIRMED"
	if unchanged {
		status = "FAILED"
		message = "管理员已在 LDC 核验全额退款，并确认面板状态与操作前一致；客户可以重新提交。"
		requestState = "REFUNDED_NOT_APPLIED"
	}
	return a.finishAdminClientResetReview(ctx, adminID, ip, order, note, "client_reset.confirm_refund", status, requestState, message, clientSnapshotIfAvailable(client, panelErr), "REFUND_UNCERTAIN", "REFUNDED")
}

func (a *App) finishAdminClientResetReview(ctx context.Context, adminID int64, ip string, order ClientResetResult, note, action, status, requestState, message string, after Snapshot, expectedPaymentStatus, paymentStatus string) error {
	afterJSON := ""
	if after.HasEnabled || after.ExpiryMS != 0 || after.TotalBytes != 0 || after.InboundCount > 0 {
		encoded, _ := json.Marshal(after)
		afterJSON = string(encoded)
	}
	now := a.nowMS()
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE client_reset_orders SET status=?,payment_status=?,external_request_state=?,error_message=?,after_snapshot=?,finished_at=?,updated_at=? WHERE order_no=? AND status=? AND payment_status=?`, status, paymentStatus, requestState, message, afterJSON, now, now, order.OrderNo, order.Status, expectedPaymentStatus)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return errors.New("订单状态已变化，请刷新后重试")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit_logs(admin_id,action,target_type,target_id,ip,details,created_at) VALUES(?,?,?,?,?,?,?)`, adminID, action, "client_reset_order", order.OrderNo, ip, note, now); err != nil {
		return err
	}
	return tx.Commit()
}

func clientResetExpectedMismatches(expected Snapshot, client panel.Client) []string {
	var mismatches []string
	if expected.ExpiryMS != client.ExpiryMS {
		mismatches = append(mismatches, "有效期与订单预期不一致")
	}
	if expected.TotalBytes != client.TotalBytes {
		mismatches = append(mismatches, "总流量额度与订单预期不一致")
	}
	if expected.HasEnabled != client.HasEnabled {
		mismatches = append(mismatches, "面板未返回可核对的启用状态")
	}
	if expected.HasEnabled && client.HasEnabled && expected.Enabled != client.Enabled {
		mismatches = append(mismatches, "账号启用状态与订单预期不一致")
	}
	if !client.HasTrafficBreakdown {
		mismatches = append(mismatches, "面板未提供完整的上下行流量，无法确认流量已清零")
	} else {
		if client.UploadBytes != 0 {
			mismatches = append(mismatches, fmt.Sprintf("上行流量尚未清零（当前 %d 字节）", client.UploadBytes))
		}
		if client.DownloadBytes != 0 {
			mismatches = append(mismatches, fmt.Sprintf("下行流量尚未清零（当前 %d 字节）", client.DownloadBytes))
		}
	}
	return mismatches
}
