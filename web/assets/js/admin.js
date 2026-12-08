const content = document.querySelector('#view-content');
const toast = document.querySelector('#toast');
const loginView = document.querySelector('#login-view');
const appView = document.querySelector('#admin-app');
let currentView = 'dashboard';
let listOffset = 0;
const pageSize = 20;
let appTimezone = 'Asia/Singapore';

function esc(value) {
  return String(value ?? '').replace(/[&<>"']/g, (char) => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[char]));
}
function cookie(name) {
  const item = document.cookie.split('; ').find((part) => part.startsWith(`${name}=`));
  return item ? decodeURIComponent(item.slice(name.length + 1)) : '';
}
async function api(url, options = {}) {
  const method = (options.method || 'GET').toUpperCase();
  const headers = {...(options.headers || {})};
  if (options.body !== undefined) headers['Content-Type'] = 'application/json';
  if (!['GET','HEAD','OPTIONS'].includes(method)) headers['X-CSRF-Token'] = cookie('admin_csrf');
  const response = await fetch(url, {credentials: 'same-origin', ...options, method, headers});
  const body = await response.json().catch(() => null);
  if (response.status === 401) {
    showLogin('登录状态已过期，请重新登录。');
    throw new Error(body?.message || '登录状态已过期');
  }
  if (!response.ok || !body?.success) throw new Error(body?.message || '请求失败');
  return body.data;
}
function notify(text, kind = '') {
  toast.textContent = text;
  toast.className = `toast ${kind}`;
  clearTimeout(notify.timer);
  notify.timer = setTimeout(() => toast.classList.add('hidden'), 3200);
}
function showLogin(text = '') {
  appView.classList.add('hidden');
  loginView.classList.remove('hidden');
  const box = document.querySelector('#login-message');
  if (text) { box.textContent = text; box.className = 'notice error'; }
  else box.classList.add('hidden');
}
function showApp(admin) {
  loginView.classList.add('hidden');
  appView.classList.remove('hidden');
  document.querySelector('#admin-name').textContent = admin.username;
  loadView(currentView);
  checkPanel();
}
function bytes(value) {
  if (!value) return '无限制';
  return `${(value / (1024 ** 3)).toLocaleString('zh-CN', {maximumFractionDigits: 2})} GiB`;
}
function usedBytes(value) {
  return `${(value / (1024 ** 3)).toLocaleString('zh-CN', {maximumFractionDigits: 2})} GiB`;
}
function trafficBytes(value) {
  let amount = Number(value) || 0;
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
  let unit = 0;
  while (amount >= 1024 && unit < units.length - 1) { amount /= 1024; unit++; }
  return `${amount.toLocaleString('zh-CN', {maximumFractionDigits: 2})} ${units[unit]}`;
}
function resetSnapshotDetails(snapshot) {
  const expiry = snapshot.expiryTime ? date(snapshot.expiryTime) : '无限期';
  const enabled = snapshot.hasEnabled ? (snapshot.enabled ? '启用' : '停用') : '未知';
  const traffic = snapshot.hasTrafficBreakdown
    ? `上行 ${usedBytes(snapshot.uploadBytes)}，下行 ${usedBytes(snapshot.downloadBytes)}`
    : '上下行流量未知（面板未提供完整数据）';
  return [
    `有效期：${expiry}`,
    `总流量：${bytes(snapshot.totalBytes)}`,
    `已用流量：${usedBytes(snapshot.usedBytes)}`,
    `流量明细：${traffic}`,
    `账号状态：${enabled}`
  ].join('\n');
}
function date(value) {
  if (!value) return '—';
  return new Intl.DateTimeFormat('zh-CN', {dateStyle: 'medium', timeStyle: 'short', timeZone: appTimezone}).format(new Date(value));
}
function pill(status) {
  const labels = {SUCCESS:'正常',FAILED:'失败',CANCELLED:'已取消付款',DISABLED:'已停用',REVIEW_REQUIRED:'待核对',PROCESSING:'处理中',RESERVED:'待执行',APPLYING:'执行中',VERIFYING:'核验中'};
  return `<span class="status-pill ${esc(String(status).toLowerCase())}">${esc(labels[status] || status)}</span>`;
}
function heading(title, description, action = '') {
  return `<div class="page-heading"><div><h2>${title}</h2><p>${description}</p></div>${action}</div>`;
}
function empty(label) { return `<div class="empty-state">${esc(label)}</div>`; }
function table(headers, rows, minWidth = '') {
  if (!rows.length) return empty('暂无数据');
  return `<div class="table-wrap"><table ${minWidth ? `style="min-width:${minWidth}"` : ''}><thead><tr>${headers.map((h) => `<th>${h}</th>`).join('')}</tr></thead><tbody>${rows.join('')}</tbody></table></div>`;
}
function setTitle(view) {
  const titles = {dashboard:'仪表盘','traffic-report':'流量报表','reset-plans':'套餐管理','client-resets':'重置记录',clients:'客户查询',settings:'系统设置'};
  document.querySelector('#view-title').textContent = titles[view] || '管理后台';
  document.querySelectorAll('.nav-item').forEach((item) => item.classList.toggle('active', item.dataset.view === view));
}
async function loadView(view) {
  currentView = view;
  setTitle(view);
  content.innerHTML = '<div class="empty-state">正在加载…</div>';
  try {
    if (view === 'dashboard') await renderDashboard();
    else if (view === 'traffic-report') await renderTrafficReport();
    else if (view === 'reset-plans') await renderResetPlans();
    else if (view === 'client-resets') await renderClientResets();
    else if (view === 'clients') await renderClients();
    else await renderSettings();
  } catch (error) { content.innerHTML = `<div class="panel-card">${esc(error.message)}</div>`; }
}
async function renderTrafficReport(query = '') {
  const report = await api(`/api/admin/traffic-report${query ? `?${query}` : ''}`);
  if (currentView !== 'traffic-report') return;
  appTimezone = report.timezone;
  function collectionStatus(label, status) {
    if (!status.firstSampleAt) return `${label}：尚未采集成功${status.lastAttemptAt && !status.lastAttemptOk ? '，最近一次采集失败' : ''}`;
    return `${label}：开始于 ${date(status.firstSampleAt)}，最近成功 ${date(status.lastSuccessAt)}${!status.lastAttemptOk ? '（最近一次采集失败）' : ''}`;
  }
  function ranking(title, firstColumn, items, showRemaining = false) {
    const rows = items.map((item, index) => {
      const remaining = item.unlimitedTraffic ? '无限制' : item.remainingBytes == null ? '—' : trafficBytes(item.remainingBytes);
      const days = item.unlimitedExpiry ? '无限期' : item.specialExpiry ? '特殊期限' : item.remainingDays == null ? '—' : `${item.remainingDays} 天`;
      const sampled = item.detailsSampledAt ? ` title="最近采集：${esc(date(item.detailsSampledAt))}"` : '';
      return `<tr><td>${index + 1}</td><td><strong>${esc(item.name)}</strong></td><td>${trafficBytes(item.uploadBytes)}</td><td>${trafficBytes(item.downloadBytes)}</td><td><strong>${trafficBytes(item.totalBytes)}</strong></td>${showRemaining ? `<td${sampled}>${remaining}</td><td${sampled}>${days}</td>` : ''}</tr>`;
    });
    return `<section class="panel-card"><h3 class="section-title">${title}</h3>${table(['排名', firstColumn, '上行', '下行', '合计', ...(showRemaining ? ['剩余流量', '剩余天数'] : [])], rows, showRemaining ? '760px' : '560px')}</section>`;
  }
  content.innerHTML = heading('流量统计报表', `按 ${esc(report.timezone)} 时区统计，默认显示最近 30 天。`) +
    `<form id="traffic-filter" class="toolbar"><label>开始日期 <input type="date" name="start" value="${esc(report.start)}" required></label><label>结束日期 <input type="date" name="end" value="${esc(report.end)}" required></label><button class="button primary" type="submit">查询</button></form>` +
    `<div class="panel-card traffic-notes"><p>${esc(collectionStatus('客户端及每日数据', report.clientStatus))}</p><p>${esc(collectionStatus('节点数据', report.nodeStatus))}</p><p>每 5 分钟采集一次，首次采集只建立基准，不包含此前历史。增量归入采集当天；跨日、停机、面板重置或手动修改计数可能造成偏差。节点使用入站计数，客户端及每日使用客户端计数，两者口径可能不同。</p><p>客户端剩余流量和剩余天数基于最近采集的面板状态，不受查询日期范围影响；不足一天按一天显示。</p>${report.hasLegacyNodeData ? '<div class="notice">修复前的节点统计可能包含历史累计流量，原数据已保留但不计入排行榜。节点数据从修复后首次采集开始统计。</div>' : ''}</div>` +
    `<div class="traffic-rankings">${ranking('每日消耗排行榜', '日期', report.days)}${ranking('节点消耗排行榜', '节点', report.nodes)}${ranking('客户端消耗排行榜', '客户端', report.clients, true)}</div>`;
  document.querySelector('#traffic-filter').addEventListener('submit', async (event) => {
    event.preventDefault();
    const form = event.currentTarget;
    const params = new URLSearchParams({start: form.elements.start.value, end: form.elements.end.value});
    try { await renderTrafficReport(params.toString()); } catch (error) { notify(error.message, 'error'); }
  });
}
function resetStatusLabel(paymentStatus) {
  const labels = {NOT_REQUIRED:'旧订单未扣积分', PENDING:'等待付款', SUCCESS:'已付款', AMOUNT_MISMATCH:'金额异常', REFUNDING:'退款处理中', REFUND_UNCERTAIN:'退款待核实', REFUNDED:'已退款'};
  return esc(labels[paymentStatus] || paymentStatus || '未知');
}
function clientResetActions(row) {
  const buttons = [];
  const orderNo = esc(row.orderNo);
  const add = (action, label) => buttons.push(`<button class="text-button" data-reset-action="${action}" data-order-no="${orderNo}">${label}</button>`);
  if (['PAYMENT_PENDING','CANCELLED'].includes(row.status) && row.paymentStatus === 'PENDING') add('confirm-payment', '手动确认收款');
  if (row.paymentStatus === 'SUCCESS') {
    add('refund', '发起全额退款');
    if (row.status === 'REVIEW_REQUIRED') add('verify-success', '核验面板状态');
  }
  if (row.paymentStatus === 'AMOUNT_MISMATCH') add('refund', '发起全额退款');
  if (row.paymentStatus === 'REFUND_UNCERTAIN') add('confirm-refund', '确认已退款');
  if (row.status === 'REVIEW_REQUIRED' && ['NOT_REQUIRED','PENDING','REFUNDED'].includes(row.paymentStatus)) {
    add('reconcile', '核对并解除');
  }
  return buttons.length ? buttons.join(' ') : '—';
}
async function renderDashboard() {
  const [stats, resets, panelStatus] = await Promise.all([
    api('/api/admin/dashboard'),
    api('/api/admin/client-resets?limit=6'),
    api('/api/admin/panel/status').catch(() => null)
  ]);
  const items = [
    ['重置总数', stats.resetTotal, '累计提交'], ['成功重置', stats.resetSuccess, '面板已确认'],
    ['待核对', stats.resetReview, '需要管理员检查'], ['今日重置', stats.todayResets, '按服务时区统计']
  ];
  const rows = resets.items.map((row) => `<tr><td><strong>${esc(row.orderNo)}</strong></td><td>${esc(row.clientEmail)}</td><td>${esc(row.planName)} · ${row.durationMonths ? `${row.durationMonths} 个月` : `${row.durationDays} 天`}</td><td>${row.pointsCost}（${resetStatusLabel(row.paymentStatus)}）</td><td>${pill(row.status)}</td><td>${date(row.createdAt)}</td></tr>`);
  content.innerHTML = heading('重置服务概览','用户按启用的套餐付款；LDC 确认付款后，服务重置流量和有效期。') + `<div class="stats-grid">${items.map(([label,value,meta])=>`<div class="stat-card"><div class="stat-label">${label}</div><div class="stat-value">${Number(value || 0).toLocaleString()}</div><div class="stat-meta">${meta}</div></div>`).join('')}</div><div class="panel-card"><h3 class="section-title">最近重置</h3>${table(['订单号','客户端 ID','套餐与期限','积分状态','处理状态','时间'],rows)}</div><div class="panel-card" style="margin-top:14px"><h3 class="section-title">面板连接</h3><p class="muted">${panelStatus ? `3x-ui ${esc(panelStatus.version)} · 主面板连接正常 · 远程节点同步状态：未知` : '当前无法读取面板状态。请在系统设置中检查连接。'}</p></div>`;
}
async function renderResetPlans() {
  const data = await api('/api/admin/client-reset-plans');
  if (currentView !== 'reset-plans') return;
  const rows = data.items.map((plan) => `<tr><td><strong>${esc(plan.name)}</strong></td><td>${trafficBytes(plan.trafficBytes)}</td><td>${Number(plan.pointsCost).toLocaleString('zh-CN')} LDC</td><td>${plan.durationMonths} 个月</td><td>${plan.sortOrder}</td><td>${plan.enabled ? '<span class="status-pill success">已启用</span>' : '<span class="status-pill disabled">已停用</span>'}</td><td><button type="button" class="text-button" data-edit-plan="${esc(plan.code)}">编辑</button></td></tr>`);
  content.innerHTML = heading('前端兑换套餐','配置名称、流量额度、积分、期限和展示顺序。停用后前端不再显示；已创建的订单仍按原套餐处理。') +
    `<div class="panel-card"><h3 class="section-title">套餐列表</h3>${table(['名称','流量额度','价格','有效期','排序','状态','操作'], rows, '760px')}</div>` +
    `<div class="panel-card" style="margin-top:16px"><h3 id="plan-form-title" class="section-title">新增套餐</h3><form id="reset-plan-form"><div class="form-grid">
      <label class="field"><span>套餐名称</span><input name="planName" maxlength="80" required placeholder="例如：50 GB"></label>
      <label class="field"><span>流量额度（GiB）</span><input name="trafficGB" type="number" min="0.01" max="${Number(data.maxTrafficGB)}" step="0.01" required></label>
      <label class="field"><span>价格（LDC 积分）</span><input name="pointsCost" type="number" min="1" max="1000000000" step="1" required></label>
      <label class="field"><span>有效期（月）</span><input name="durationMonths" type="number" min="1" max="120" step="1" value="1" required></label>
      <label class="field"><span>排序（越小越靠前）</span><input name="sortOrder" type="number" min="-100000" max="100000" step="1" value="0" required></label>
    </div><label class="checkbox-row"><input name="enabled" type="checkbox" checked>在前端启用此套餐</label><div class="modal-actions"><button class="button primary" type="submit">保存套餐</button><button class="button subtle hidden" type="button" id="cancel-plan-edit">取消编辑</button></div></form></div>`;
  const form = document.querySelector('#reset-plan-form');
  let editing = null;
  const cancel = document.querySelector('#cancel-plan-edit');
  function resetForm() {
    editing = null;
    form.reset();
    document.querySelector('#plan-form-title').textContent = '新增套餐';
    cancel.classList.add('hidden');
  }
  cancel.addEventListener('click', resetForm);
  content.querySelectorAll('[data-edit-plan]').forEach((button) => button.addEventListener('click', () => {
    const plan = data.items.find((item) => item.code === button.dataset.editPlan);
    if (!plan) return;
    editing = plan;
    form.elements.planName.value = plan.name;
    form.elements.trafficGB.value = (plan.trafficBytes / (1024 ** 3)).toFixed(2);
    form.elements.pointsCost.value = plan.pointsCost;
    form.elements.durationMonths.value = plan.durationMonths;
    form.elements.sortOrder.value = plan.sortOrder;
    form.elements.enabled.checked = plan.enabled;
    document.querySelector('#plan-form-title').textContent = '编辑套餐';
    cancel.classList.remove('hidden');
    form.elements.planName.focus();
    form.scrollIntoView({behavior:'smooth', block:'nearest'});
  }));
  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    const button = form.querySelector('button[type="submit"]');
    const payload = {name: form.elements.planName.value, trafficGB: Number(form.elements.trafficGB.value), pointsCost: Number(form.elements.pointsCost.value), durationMonths: Number(form.elements.durationMonths.value), sortOrder: Number(form.elements.sortOrder.value), enabled: form.elements.enabled.checked, version: editing?.version || 0};
    button.disabled = true;
    try {
      await api(editing ? `/api/admin/client-reset-plans/${encodeURIComponent(editing.code)}` : '/api/admin/client-reset-plans', {method: editing ? 'PUT' : 'POST', body: JSON.stringify(payload)});
      notify('套餐已保存', 'success');
      await renderResetPlans();
    } catch (error) { notify(error.message, 'error'); }
    finally { button.disabled = false; }
  });
}
function pager(total) {
  const first = total ? listOffset + 1 : 0;
  const last = Math.min(listOffset + pageSize, total);
  return `<div class="pagination"><span>显示 ${first}-${last} 条，共 ${total} 条</span><div><button class="button subtle" data-page="prev" ${listOffset <= 0 ? 'disabled' : ''}>上一页</button> <button class="button subtle" data-page="next" ${listOffset + pageSize >= total ? 'disabled' : ''}>下一页</button></div></div>`;
}
async function renderClientResets() {
  const data = await api(`/api/admin/client-resets?limit=${pageSize}&offset=${listOffset}`);
  const rows = data.items.map((r) => `<tr><td><strong>${esc(r.orderNo)}</strong></td><td>${esc(r.paymentTradeNo || '—')}</td><td>${esc(r.paymentMoney || '—')}</td><td>${esc(r.clientEmail)}</td><td>${esc(r.planName)} · ${r.durationMonths ? `${r.durationMonths} 个月` : `${r.durationDays} 天`}</td><td>${r.pointsCost}（${resetStatusLabel(r.paymentStatus)}）</td><td>${pill(r.status)}</td><td>${date(r.createdAt)}</td><td>${esc(r.errorMessage || '—')}</td><td>${clientResetActions(r)}</td></tr>`);
  content.innerHTML = heading('客户端重置记录','管理员可手动确认 LDC 收款、核验重置结果或随时发起全额退款。退款结果不确定时，可先在 LDC 核对再手动确认。') + `<div class="panel-card">${table(['订单号','LDC 交易号','实付积分','客户端 ID','套餐与期限','积分','处理状态','时间','处理信息','操作'],rows,'1600px')}${pager(data.total)}</div>`;
}
async function renderClients() {
  const clients = await api('/api/admin/clients?limit=200');
  const rows = clients.items.map((c) => `<tr><td><strong>${esc(c.email)}</strong></td><td>${c.enabled ? pill('SUCCESS') : pill('DISABLED')}</td><td>${date(c.expiryTime)}</td><td>${bytes(c.totalBytes)}</td><td>${usedBytes(c.usedBytes)}</td><td>${c.inboundIds.length}</td></tr>`);
  content.innerHTML = heading('客户查询','只读读取主面板客户端状态；同步状态未被面板确认时显示未知。') + `<div class="panel-card">${table(['客户端 ID','状态','到期时间','总流量','已用流量','关联入站'],rows)}</div>`;
}
async function checkPanel() {
  try {
    const status = await api('/api/admin/panel/status');
    const pillEl = document.querySelector('#panel-pill');
    pillEl.textContent = `面板已连接 · ${status.version}`;
    pillEl.className = 'status-pill success';
  } catch {
    const pillEl = document.querySelector('#panel-pill');
    pillEl.textContent = '面板未连接';
    pillEl.className = 'status-pill failed';
  }
}
async function renderSettings() {
  const status = await api('/api/admin/settings');
  content.innerHTML = heading('系统设置','面板连接信息由服务器环境变量管理，不会在页面中显示令牌。') + `<div class="panel-card"><h3 class="section-title">3x-ui 主面板</h3><div class="detail-grid"><div class="detail-item"><span>运行模式</span><strong>${esc(status.panelMode)}</strong></div><div class="detail-item"><span>API 令牌</span><strong>${status.tokenConfigured ? '已配置' : '未配置'}</strong></div><div class="detail-item"><span>当前状态</span><strong>${status.connected ? `连接正常 · ${esc(status.version)}` : '尚未连接'}</strong></div><div class="detail-item"><span>节点同步</span><strong>未知</strong></div></div><div class="modal-actions"><button id="check-panel" class="button primary">测试面板连接</button><button id="download-backup" class="button subtle">下载数据库备份</button></div></div><div class="panel-card" style="margin-top:14px"><h3 class="section-title">管理员安全</h3><p class="muted">修改管理员密码后，当前所有会话都会退出。</p><button id="change-password" class="button subtle">修改密码</button></div>`;
  document.querySelector('#check-panel').addEventListener('click', async () => {await checkPanel();notify('面板连接检查已完成');renderSettings();});
  document.querySelector('#download-backup').addEventListener('click', async () => {
    try {
      const response = await fetch('/api/admin/backup', {method:'POST', credentials:'same-origin', headers:{'X-CSRF-Token':cookie('admin_csrf')}});
      if (response.status === 401) { showLogin('登录状态已过期，请重新登录。'); throw new Error('登录状态已过期'); }
      if (!response.ok) throw new Error('备份下载失败');
      const blob = await response.blob();
      const link = document.createElement('a');
      link.href = URL.createObjectURL(blob);
      link.download = `client-reset-backup-${new Date().toISOString().replaceAll(':','-')}.db`;
      link.click();
      setTimeout(() => URL.revokeObjectURL(link.href), 1000);
      notify('数据库备份已下载','success');
    } catch (error) { notify(error.message,'error'); }
  });
  document.querySelector('#change-password').addEventListener('click', () => {
    const oldPassword = prompt('请输入当前密码');
    if (oldPassword === null) return;
    const newPassword = prompt('请输入新密码（至少 12 个字符）');
    if (newPassword === null) return;
    api('/api/admin/auth/change-password', {method:'POST',body:JSON.stringify({currentPassword:oldPassword,newPassword})}).then(()=>showLogin('密码已修改，请使用新密码登录。')).catch((error)=>notify(error.message,'error'));
  });
}

document.querySelector('#login-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  const form = event.currentTarget;
  const button = form.querySelector('button[type="submit"]');
  button.disabled = true;
  try {
    const data = await api('/api/admin/auth/login', {method:'POST',body:JSON.stringify({username:form.elements.username.value,password:form.elements.password.value})});
    form.reset();
    showApp(data.admin);
  } catch (error) {
    const box = document.querySelector('#login-message');
    box.textContent = error.message;
    box.className = 'notice error';
  } finally { button.disabled = false; }
});
document.querySelector('#logout-button').addEventListener('click', async () => {
  try { await api('/api/admin/auth/logout',{method:'POST',body:'{}'}); } catch {}
  document.cookie = 'admin_csrf=; Max-Age=0; path=/; SameSite=Strict';
  showLogin();
});
document.querySelector('#navigation').addEventListener('click', (event) => {
  const item = event.target.closest('[data-view]');
  if (!item) return;
  document.querySelector('.sidebar').classList.remove('open');
  listOffset = 0;
  loadView(item.dataset.view);
});
document.querySelector('#menu-toggle').addEventListener('click', () => document.querySelector('.sidebar').classList.toggle('open'));
document.addEventListener('click', (event) => {
  const action = event.target.closest('[data-reset-action]');
  if (action) {
    const orderNo = action.dataset.orderNo;
    const kind = action.dataset.resetAction;
    if (kind === 'verify-success') {
      api(`/api/admin/client-resets/${encodeURIComponent(orderNo)}/verify`)
        .then((check) => {
          const summary = [
            check.matchesExpected ? '核验结果：当前面板状态符合订单预期。' : '核验结果：当前面板状态未达到订单预期。',
            `检查时间：${date(check.checkedAt)}`,
            '',
            '订单预期：',
            resetSnapshotDetails(check.expected),
            '',
            '面板当前状态：',
            resetSnapshotDetails(check.current),
            ...(check.mismatches.length ? ['', '未通过项目：', ...check.mismatches.map((item) => `• ${item}`)] : [])
          ].join('\n');
          window.alert(summary);
          const overrideMismatch = !check.matchesExpected;
          if (overrideMismatch && !window.confirm('面板状态与订单预期有差异。只有你已在 3x-ui 面板人工核实本次重置确已完成，才应继续确认成功。是否继续？')) return;
          const defaultNote = overrideMismatch
            ? '已人工核验，确认重置已完成；差异原因：'
            : '';
          const note = prompt(
            overrideMismatch
              ? '请补充人工核验依据和差异原因。说明需保留“人工核验”“重置已完成”，并填写“差异原因：”后的内容；提交时服务会重新读取并保存当前面板状态。'
              : '核验时面板状态符合订单预期。请填写人工确认说明；提交时服务会再次读取面板。',
            defaultNote
          );
          if (!note?.trim()) return;
          return api(`/api/admin/client-resets/${encodeURIComponent(orderNo)}/confirm-success`, {
            method:'POST', body:JSON.stringify({note, overrideMismatch})
          }).then(() => {
            notify('已手动确认重置成功','success');
            renderClientResets();
          });
        })
        .catch((error) => notify(error.message,'error'));
      return;
    }
    let note = '';
    let endpoint = '';
    let payload = {};
    if (kind === 'confirm-payment') {
      const tradeNo = prompt('请填写 LDC 后台显示的 trade_no：');
      if (!tradeNo?.trim()) return;
      note = prompt('请填写包含“LDC 收款”的核对说明：', '已在 LDC 核对该交易号与订单金额，确认收款成功。');
      if (note === null || !note.trim()) return;
      endpoint = 'confirm-payment';
      payload = {tradeNo: tradeNo.trim(), note};
    } else if (kind === 'refund') {
      if (!confirm('将通过 LDC 对此订单发起全额退款，是否继续？')) return;
      note = prompt('请填写退款原因：');
      if (note === null || !note.trim()) return;
      endpoint = 'refund';
      payload = {note};
    } else if (kind === 'confirm-refund') {
      note = prompt('请先在 LDC 核对全额退款已完成，再填写包含“LDC 退款”的核对说明：', '已在 LDC 核实全额退款成功。');
      if (note === null || !note.trim()) return;
      endpoint = 'confirm-refund';
      payload = {note};
    } else if (kind === 'reconcile') {
      note = prompt('系统会确认面板额度、期限和启用状态与操作前一致后解除订单。请填写核对说明：', '已复核面板当前状态与操作前一致，确认本次重置未执行。');
      if (note === null || !note.trim()) return;
      endpoint = 'reconcile';
      payload = {note};
    }
    api(`/api/admin/client-resets/${encodeURIComponent(orderNo)}/${endpoint}`, {method:'POST',body:JSON.stringify(payload)})
      .then(() => {notify(kind === 'refund' ? 'LDC 全额退款已处理' : '订单操作已处理','success');renderClientResets();})
      .catch((error) => notify(error.message,'error'));
    return;
  }
  const page = event.target.closest('[data-page]');
  if (!page || page.disabled || currentView !== 'client-resets') return;
  listOffset = Math.max(0, listOffset + (page.dataset.page === 'next' ? pageSize : -pageSize));
  renderClientResets();
});
fetch('/api/public/config').then((response) => response.json()).then((body) => {if(body?.data?.timezone) appTimezone = body.data.timezone;}).catch(() => {});
api('/api/admin/auth/me').then((data) => showApp(data.admin)).catch(() => showLogin());
