'use strict';
'require baseclass';
'require view.airsim.ui as ui';
'require view.airsim.appearance as appearance';
'require rpc';
'require poll';

var getStatus = rpc.declare({ object: 'airsim', method: 'status', expect: {} });
var callAction = rpc.declare({ object: 'airsim', method: 'call_action', params: ['action', 'number', 'call_id', 'operation_id'], expect: {}, reject: true, nobatch: true });
var actions = {};
['start', 'stop', 'pair_start', 'pair_cancel', 'number_refresh'].forEach(function(name) {
 actions[name] = rpc.declare({ object: 'airsim', method: name, expect: {} });
});

return baseclass.extend({
 load: function() { return getStatus(); },
 render: function(data, embedded, webphone) {
  var browser = null;
  var current = data || {}, pending = '', previousVersion = '', callOptions = '', dialAttempt = null;
  var root, nodes = {}, buttons = {};
  var pairSnapshot = null, pairDeadline = 0;
  function pairingRemaining(s) {
   if (!s.pairing) { pairSnapshot = null; pairDeadline = 0; return 0; }
   // Device and browser wall clocks can differ by hours. Anchor the server's
   // remaining lifetime to a monotonic browser clock, retaining the deadline
   // when a pending action re-renders the same status snapshot.
   if (s.pairing !== pairSnapshot) {
    pairSnapshot = s.pairing;
    var remaining = Object.prototype.hasOwnProperty.call(pairSnapshot, 'remaining_ms') ? pairSnapshot.remaining_ms : pairSnapshot.expires_at - Date.now();
    pairDeadline = performance.now() + (Number.isFinite(remaining) && remaining > 0 ? Math.min(remaining, 120000) : 0);
   }
   return Math.max(0, pairDeadline - performance.now());
  }
  function text(key, tag, className, content) {
   nodes[key] = E(tag, { 'class': className || '' }, content || '');
   return nodes[key];
  }
  function set(key, value) { if (nodes[key].textContent !== String(value)) nodes[key].textContent = String(value); }
  function ready(s) { return !!(s.running && s.agent && s.agent.reachable && (!s.audio_setup || s.audio_setup === 'ready')); }
  function callLabel(state) { return ({ incoming: '来电响铃', waiting: '等待接听', dialing: '正在拨号', alerting: '对方振铃', ringing: '对方振铃', active: '已接通', held: '通话保持' })[state] || '状态待确认'; }
  function callMessage(kind, title, description) {
   nodes.callFeedback.className = 'as-feedback as-feedback-' + kind;
   nodes.callFeedback.hidden = false;
   set('callFeedbackTitle', title); set('callFeedbackDescription', description);
  }
  function syncCalls(s) {
   var state = s.calls || {}, calls = Array.isArray(state.calls) ? state.calls.filter(function(c) { return c && c.state !== 'ended'; }) : [], available = ready(s) && state.available;
   var options = JSON.stringify(calls.map(function(c) { return [c.id, c.number, c.state]; }));
   if (options !== callOptions) {
    var selected = nodes.callSelect.value;
    nodes.callSelect.replaceChildren(E('option', { value: '' }, calls.length ? '选择要操作的通话' : '当前没有通话'));
    calls.forEach(function(c) {
     var option = E('option', { value: c.id });
     option.textContent = (c.number || '号码隐藏') + ' · ' + callLabel(c.state);
     nodes.callSelect.appendChild(option);
    });
    nodes.callSelect.value = calls.some(function(c) { return c.id === selected; }) ? selected : '';
    // Select a single fresh call without retargeting an old selection.
    if (browser && calls.length===1 && !selected && (!callOptions || callOptions==='[]')) nodes.callSelect.value=calls[0].id;
    callOptions = options;
   }
   var target = calls.find(function(c) { return c.id === nodes.callSelect.value; });
   nodes.callSelect.disabled = !!pending || !available || !calls.length;
   nodes.dialNumber.disabled = !!pending || !available || !!calls.length;
   buttons.dial.disabled = !!pending || !available || !!calls.length || !nodes.dialNumber.value.trim();
   buttons.answer.disabled = !!pending || !available || !target || ['incoming', 'waiting'].indexOf(target.state) < 0;
   buttons.hangup.disabled = !!pending || !available || !target;
   buttons.dial.textContent = pending === 'dial' ? '正在拨号…' : '拨号';
   buttons.answer.textContent = pending === 'answer' ? '正在接听…' : '接听';
   buttons.hangup.textContent = pending === 'hangup' ? '正在挂断…' : '挂断';
   set('callStatus', !available ? state.error || '等待电话服务就绪' : calls.length ? calls.length + ' 路通话 · ' + calls.map(function(c) { return callLabel(c.state); }).join(' / ') : '当前空闲，可以拨号');
   if (browser) browser.update(s, !!pending);
   set('call', !available ? '状态待确认' : calls.length ? calls.map(function(c) { return callLabel(c.state); }).join(' / ') : '待机');
  }
  function message(kind, title, description) {
   nodes.feedback.className = 'as-feedback as-feedback-' + kind;
   nodes.feedback.hidden = false;
   set('feedbackTitle', title); set('feedbackDescription', description);
  }
  function row(label, key) { return E('div', { 'class': 'as-row' }, [E('dt', {}, label), text(key, 'dd')]); }
  function button(label, action, className) {
   buttons[action] = E('button', { 'type': 'button', 'class': 'as-button ' + className,
    'click': function() { return ['dial', 'answer', 'hangup'].indexOf(action) >= 0 ? runCall(action) : run(action); } }, label);
   return buttons[action];
  }
  function refresh(s) {
   current = s;
   var online = ready(s), sim = s.sim || {}, audio = s.audio || {}, relay = s.relay || {};
   var setupBlocked = !!s.audio_setup && s.audio_setup !== 'ready';
   var setupCopy = s.audio_setup === 'reboot_required' ? '音频组件已安装，请重启进入 OpenWrt 一次，系统会自动完成准备。' :
    s.audio_setup === 'failed' || s.audio_setup === 'not_prepared' ? '音频安装准备未完成，请检查安装结果；当前还不能通话。' : '音频组件正在准备，请稍候。';
   var remaining = pairingRemaining(s);
   var paired = remaining > 0 ? s.pairing : null;
   if (s.version) previousVersion = s.version;
   set('version', previousVersion ? 'v' + previousVersion : 'DJ4G · OpenWrt');
   set('live', setupBlocked ? s.audio_setup === 'reboot_required' ? '需重启完成安装' : '音频准备未完成' : pending === 'start' ? '正在启动' : pending === 'stop' ? '正在关闭' : online ? '服务运行中' : s.service_alive ? '服务连接中' : '服务已关闭');
   nodes.live.className = 'as-pill ' + (online ? 'as-pill-green' : 'as-pill-neutral');
   set('number', sim.phone_number || (online ? '等待号码' : '—'));
   set('numberHint', !online ? '启动服务后，自动读取 SIM 本机号码。' : sim.phone_number ? 'SIM 自动读取 · ' + (sim.phone_number_updated_at ? new Date(sim.phone_number_updated_at).toLocaleTimeString() + ' 更新' : '实时同步') : sim.phone_number_status === 'not_provided' ? 'SIM 未存储本机号码。可点击右侧重新读取。' : '正在读取，约每 30 秒自动刷新。');
   set('sim', !online ? '等待服务启动' : sim.sim_inserted ? '已就绪' : '未就绪');
   set('network', sim.reg_status_text || '等待检测');
   set('operator', sim.operator || '基带暂未提供');
   var signalLabel = ({csq_rssi:'RSSI',vendor_rsrp:'RSRP'})[sim.signal_source] || '';
   set('signal', sim.signal_dbm != null ? sim.signal_dbm + ' dBm' + (signalLabel ? ' · ' + signalLabel : '') : '基带暂未提供');
   set('call', s.call_active ? '通话进行中' : online ? '待机' : '—');
   set('audio', setupBlocked ? s.audio_setup === 'reboot_required' ? '需重启完成准备' : '尚未准备完成' : s.audio_available ? '已识别' : '等待检测');
   set('address', s.lan_ip || '—');
   set('relay', relay.last_error ? '连接暂时异常' : relay.configured ? '已配置' : '尚未配置');
   set('frames', audio.uplink_frames != null ? audio.uplink_frames + ' / ' + audio.downlink_frames : '—');
   var d=audio.last_uplink_session||{},live=d.running===true,known=d.received_frames!=null;
   function level(n){return n>0?(20*Math.log10(n/32768)).toFixed(1)+' dBFS':n===0?'无信号':'—';}
   function gap(age){return age<0?'未收到':age>=1000?(age/1000).toFixed(1)+' 秒前':'正常';}
   set('uplinkFrames',known?d.received_frames+' / '+d.written_frames:'—');
   set('uplinkPeak',live?level(d.output_peak):known?'上次最高 '+level(d.output_max):'—');
   set('duplex',!known?'暂无音频会话':!live?'上次音频会话已结束':d.elapsed_ms<1500?'正在连接':
    '上行接收 '+gap(d.receive_age_ms)+' · 写入 '+gap(d.write_age_ms)+' · 下行采集 '+gap(d.capture_age_ms)+' · 发送 '+gap(d.send_age_ms));
   var advice={cloud_input:'云端上行中断，检查手机网络',client_input:'上行未到达，检查客户端连接',device_output:'上行写入中断，检查声卡',
    device_input:'下行采集中断，检查声卡',client_output:'下行发送中断，检查网络',device_write:'声卡写入异常',
    down_sustained:'下行已连续安静 8 秒以上，请核对对方是否在说话',up_quiet:'上行持续安静，请核对麦克风或手动静音',down_quiet:'下行持续安静，请核对对端声音',up_jitter:'上行出现抖动',down_jitter:'下行出现抖动',up_clip:'上行可能失真，调低麦克风音量',down_clip:'模块下行信号可能失真'};
   var hints=Array.isArray(audio.diagnosis)?audio.diagnosis.map(function(k){return advice[k];}).filter(Boolean):[];
   set('diagnosis',!online?'等待服务启动':audio.warmup_state==='failed'&&!live?'声卡预热失败，请检查音频设备':
    !known||!Array.isArray(audio.diagnosis)?'暂无诊断':(live?'本次 · ':'上次 · ')+(d.elapsed_ms<2000?'采样时间不足':hints.join(' · ')||'未发现明显传输异常'));
   var net=audio.cloud_uplink;
   set('cloudRx',net?net.frames+' 帧 · '+gap(net.age_ms)+' · 恢复请求 '+net.hints:'—');
   set('warmState',({requested:'已请求，正在准备',ready:'已就绪',streaming:'音频通道已接管',idle:'待机',failed:'预热失败',unknown:'状态暂不可用'})[audio.warmup_state]||'—');
   set('highest',known?level(d.input_max)+' / '+level(d.output_max):'—');
   set('downFrames',known?d.capture_frames+' / '+d.sent_downlink_frames:'—');
   set('upLevels',known?level(live?d.input_peak:d.input_max)+' / '+level(live?d.output_peak:d.output_max):'—');
   set('downLevels',known?level(live?d.capture_peak:d.raw_downlink_peak)+' / '+level(live?d.send_peak:d.send_max):'—');
   set('gaps',known?d.read_gaps_80ms+' / '+d.capture_gaps_80ms:'—');
   set('fill',known?d.fill_frames+' / '+d.dropped_frames:'—');
   set('clip',known?d.uplink_full_scale_samples+' / '+d.raw_downlink_full_scale_samples:'—');
   set('limit',known?d.up_limited_samples+' / '+d.down_limited_samples:'—');
   set('audioError', audio.last_error === 'EOF' || !audio.last_error ? '无' : audio.last_error);
   set('relayError', relay.last_error || '暂无错误记录');
   set('updated', '状态更新于 ' + new Date().toLocaleTimeString());
   set('serviceCopy', setupBlocked ? setupCopy : online ? '电话网关已就绪，可继续配对客户端。' : '启动电话网关，连接你的 AirSIM 客户端。');
   buttons.start.disabled = !!pending || online || setupBlocked;
   buttons.stop.disabled = !!pending || (!s.service_alive && !s.running) || !!s.call_active;
   buttons.number_refresh.disabled = !!pending || !online;
   buttons.pair_start.disabled = !!pending || !online;
   buttons.pair_cancel.disabled = !!pending || !paired;
   buttons.start.textContent = pending === 'start' ? '正在启动…' : online ? '服务已启动' : '启动服务';
   buttons.stop.textContent = pending === 'stop' ? '正在关闭…' : '关闭服务';
   buttons.pair_start.textContent = pending === 'pair_start' ? '正在获取…' : paired ? '重新获取配对码' : '获取配对码';
   buttons.number_refresh.textContent = pending === 'number_refresh' ? '正在读取…' : '重新读取号码';
   set('stopHint', s.calls && s.calls.available === false ? '通话状态待确认，暂不能关闭服务。' : s.call_active ? '通话结束后才能关闭服务。' : '关闭服务将停止电话网关与 Bonjour 发现。');
   set('discovery', paired ? '配对窗口已开启 · 手动 IP：' + (s.tunnel_ip || s.lan_ip || '未知') + ' · 配对端口：' + s.pairing_port : '配对窗口未开启');
   nodes.discovery.className = 'as-discovery' + (paired ? ' is-active' : '');
   set('code', paired ? paired.code : '— — — — — —');
   set('countdown', paired ? Math.ceil(remaining / 1000) + ' 秒后失效，可通过局域网自动发现或私网 IP 配对' : online ? '获取配对码时，同步开启 120 秒 Bonjour 发现。' : '请先启动服务，再获取配对码。');
   nodes.code.className = 'as-code' + (paired ? ' is-active' : '');
   syncCalls(s);
   root && root.setAttribute('aria-busy', pending ? 'true' : 'false');
  }
  async function waitFor(predicate, timeout) {
   var deadline = Date.now() + timeout;
   while (Date.now() < deadline) {
    var s = await getStatus(); refresh(s);
    if (predicate(s)) return s;
    await new Promise(function(resolve) { setTimeout(resolve, 1200); });
   }
   throw new Error('等待服务状态确认超时，请检查设备状态后重试。');
  }
  async function run(action) {
   if (pending) return;
   pending = action; refresh(current);
   message('pending', action === 'start' ? '正在启动服务' : action === 'stop' ? '正在关闭服务' : action === 'number_refresh' ? '正在读取 SIM 号码' : '正在更新配对状态', action === 'start' ? '首次启动可能需要约一分钟，请稍候。' : '正在等待设备确认…');
   try {
    var result = await actions[action]();
    if (result.error) throw new Error(result.error);
    if (action === 'start') {
     await waitFor(ready, 90000);
     message('success', '服务启动成功', '下一步：点击下方“获取配对码”，同时开启 Bonjour 发现。');
    } else if (action === 'stop') {
     await waitFor(function(s) { return s.service_alive === false && s.running === false; }, 45000);
     message('success', '服务已成功关闭', '电话网关与 Bonjour 发现已停止。需要连接时，再次启动即可。');
    } else {
     var updated = await getStatus(); refresh(updated);
     if (action === 'pair_start') {
      if (!updated.pairing) throw new Error('未确认配对窗口已开启，请重试。');
      message('success', '配对码已就绪，Bonjour 发现已开启', '在同一局域网的 AirSIM 中添加设备，选择列表里自动发现的设备并输入配对码。');
     } else if (action === 'pair_cancel') {
      if (updated.pairing) throw new Error('配对窗口仍在运行，请重试。');
      message('success', '配对窗口已关闭', 'Bonjour 配对发现已停止，已有客户端连接不受影响。');
     } else message(result.phone_number ? 'success' : 'info', result.phone_number ? '本机号码已更新' : 'SIM 未提供本机号码', result.phone_number ? '号码已同步到设备状态和经过认证的 AirSIM 网关。' : '该 SIM 未存储本机号码；不会使用来电号码或测试号码代替。');
    }
   } catch (err) {
    message('error', '操作未完成', err.message || '无法连接设备，请稍后重试。');
   } finally { pending = ''; refresh(current); }
  }
  async function runCall(action) {
   if (pending || buttons[action].disabled) return;
   if (browser && browser.handles(action)) return browser.act(action);
   var number = nodes.dialNumber.value.trim().replace(/[ ()-]/g, ''), id = nodes.callSelect.value, operation = '';
   if (action === 'dial') {
    if (!/^\+?[0-9]{3,20}$/.test(number)) { callMessage('error', '号码格式不正确', '请输入 3–20 位数字，可在开头使用 +。'); nodes.dialNumber.focus(); return; }
    if (dialAttempt && dialAttempt.number !== number) { callMessage('error', '上次拨号结果待确认', '请先检查上次通话状态；不会把未确认请求改拨到其他号码。'); return; }
    if (!dialAttempt) {
     // crypto.randomUUID may not be available on OpenWrt's HTTP origin.
     var random = new Uint8Array(16); crypto.getRandomValues(random);
     dialAttempt = { number: number, id: Array.from(random).map(function(n) { return n.toString(16).padStart(2, '0'); }).join('') };
    }
    operation = dialAttempt.id;
   } else if (!id) return;
   pending = action; refresh(current);
   callMessage('pending', action === 'dial' ? '正在发起拨号' : action === 'answer' ? '正在接听所选通话' : '正在挂断所选通话', '正在等待 DJ4G 确认，请勿重复操作。');
   try {
    var result = await callAction(action, action === 'dial' ? number : '', id, operation);
    if (!result.ok || result.error) throw new Error(result.error || '未收到有效操作回执，请先查看实时状态。');
    if (action === 'dial') dialAttempt = null;
    callMessage('success', action === 'dial' ? '拨号已发起' : action === 'answer' ? '所选通话已接听' : '所选通话已挂断', action === 'dial' ? '请等待对方接听，下方状态会自动更新。浏览器不提供通话音频。' : action === 'answer' ? '请检查 AirSIM 客户端的音频连接；浏览器不传输声音。' : '其他通话不会被自动挂断。');
    try { refresh(await getStatus()); } catch (_) { callMessage('info', '操作已确认，状态刷新暂不可用', '请等待自动刷新，不要重复拨号。'); }
   } catch (err) {
    callMessage('error', '通话操作未完成', (err.message || '网络请求失败') + (action === 'dial' ? ' 若重试相同号码，将复用本次操作编号，不重复发送拨号。' : ''));
   } finally { pending = ''; refresh(current); }
  }
  nodes.feedback = E('div', { 'class': 'as-feedback', 'role': 'status', 'aria-live': 'polite', 'hidden': true }, [
   text('feedbackTitle', 'strong'), text('feedbackDescription', 'p')
  ]);
  nodes.callFeedback = E('div', { 'class': 'as-feedback', 'role': 'status', 'aria-live': 'polite', 'hidden': true }, [text('callFeedbackTitle', 'strong'), text('callFeedbackDescription', 'p')]);
  nodes.dialNumber = E('input', { id: 'as-dial-number', type: 'tel', inputmode: 'tel', autocomplete: 'off', maxlength: 32, placeholder: '输入电话号码', 'class': 'as-dial-input', 'aria-describedby': 'as-dial-help', input: function() { syncCalls(current); }, keydown: function(event) { if (event.key === 'Enter') { event.preventDefault(); runCall('dial'); } } });
  nodes.callSelect = E('select', { id: 'as-call-select', 'class': 'as-call-select', change: function() { syncCalls(current); } }, [E('option', { value: '' }, '当前没有通话')]);
  nodes.dialHelp = E('p', {id:'as-dial-help','class':'as-caption'},'可能产生通话费用。仅控制通话时，声音由客户端处理。');
  root = E('div', { 'class': 'as-root' }, [
   E('link', { 'rel': 'stylesheet', 'href': L.resource('view/airsim/overview.css') }),
   E('header', { 'class': 'as-header' }, [E('div', {}, [E('div', { 'class': 'as-eyebrow' }, 'AirSIM · 电话网关'), E('h2', {}, '这台 DJ4G，先在这一页看清楚。'), E('p', {}, '查看设备状态、配对手机，或在下方接打电话。')]), text('version', 'span', 'as-version')]),
   E('div', { 'class': 'as-layout' }, [
    E('section', { 'class': 'as-card as-status', 'aria-label': '设备状态' }, [
     E('div', { 'class': 'as-card-heading' }, [E('h3', {}, '设备状态'), text('live', 'span', 'as-pill')]),
     E('div', { 'class': 'as-number-block' }, [E('span', { 'class': 'as-label' }, 'SIM 本机号码'), text('number', 'div', 'as-number'), text('numberHint', 'p', 'as-caption')]),
     E('dl', { 'class': 'as-status-list' }, [row('SIM 卡', 'sim'), row('移动网络', 'network'), row('运营商', 'operator'), row('信号强度', 'signal'), row('当前通话', 'call'), row('网页电话','webHealth'), row('录音存储','diskHealth'), row('自动恢复','guardHealth'), row('音频设备', 'audio'), row('音频状态', 'duplex'), row('通话诊断', 'diagnosis'), row('上行接收 / 写入', 'uplinkFrames'), row('下行采集 / 发送', 'downFrames'), row('上行写入峰值', 'uplinkPeak'), row('设备地址', 'address')]),
     E('details', { 'class': 'as-details' }, [E('summary', {}, '连接与诊断'), E('dl', {}, [row('云端 Relay', 'relay'), row('累计上行 / 下行帧', 'frames'),row('音频预热','warmState'),row('云端上行接收','cloudRx'),row('上行输入 / 写入峰值','upLevels'),row('本次上行最高值（输入 / 写入）','highest'),row('下行采集 / 发送峰值','downLevels'),row('上 / 下行间断 ≥ 80 ms','gaps'),row('上行补帧 / 丢帧','fill'),row('上 / 下行满幅采样','clip'),row('上 / 下行限幅采样','limit'), row('最近音频错误', 'audioError')]), E('p',{'class':'as-caption'},'通话中显示近 1 秒峰值，结束后显示本次最高值。网页上行已在浏览器调节。写入与发送只代表网关完成传输，无法确认对方播放。'), text('relayError', 'p', 'as-technical')]),
     text('updated', 'p', 'as-updated')
    ]),
    E('div', { 'class': 'as-actions' }, [
     E('section', { 'class': 'as-card', 'aria-label': '服务控制' }, [E('div', { 'class': 'as-step-heading' }, [E('span', { 'class': 'as-step' }, '01'), E('h3', {}, '启动服务')]), text('serviceCopy', 'p', 'as-copy'),
      E('div', { 'class': 'as-buttons' }, [button('启动服务', 'start', 'as-primary'), button('关闭服务', 'stop', 'as-secondary')]),
      text('stopHint', 'p', 'as-caption'), nodes.feedback,
      button('重新读取号码', 'number_refresh', 'as-text-button')
     ]),
     E('section', { 'class': 'as-card as-pair', 'aria-label': '配对客户端' }, [
      E('div', { 'class': 'as-step-heading' }, [E('span', { 'class': 'as-step' }, '02'), E('h3', {}, '配对客户端')]),
      E('p', { 'class': 'as-copy' }, '让 iPhone 与 DJ4G 处于同一局域网。'),
      E('div', { 'class': 'as-code-area' }, [text('discovery', 'p', 'as-discovery'), text('code', 'div', 'as-code'), text('countdown', 'p', 'as-caption')]),
      E('div', { 'class': 'as-buttons' }, [button('获取配对码', 'pair_start', 'as-primary'), button('关闭配对', 'pair_cancel', 'as-secondary')]),
      E('ol', { 'class': 'as-instructions' }, [E('li', {}, '在 AirSIM 中打开“添加设备”。'), E('li', {}, '选择自动发现的 AirSIM 设备。'), E('li', {}, '输入上方六位配对码，完成连接。')]),
      E('a',{'class':'as-button as-secondary',href:L.url('admin/services/airsim/clients')},'管理已配对客户端')
     ])
    ]),
    nodes.dialCard = E('section', { 'class': 'as-card as-dial', 'id':'as-overview-phone', 'aria-label': '拨号与通话' }, [
     E('div', { 'class': 'as-step-heading' }, [E('span', { 'class': 'as-step' }, '03'), E('h3', {}, '拨号与通话')]),
     nodes.dialCopy = E('p', { 'class': 'as-copy' }, '使用 DJ4G 的 SIM 卡发起电话。'),
     nodes.dialLabel = E('label', { 'for': 'as-dial-number', 'class': 'as-field-label' }, '拨打号码'),
     nodes.dialEntry = E('div', { 'class': 'as-dial-entry' }, [nodes.dialNumber, button('拨号', 'dial', 'as-primary')]),
     nodes.dialHelp,
     text('callStatus', 'p', 'as-call-status'),
     nodes.callLabel = E('label', { 'for': 'as-call-select', 'class': 'as-field-label' }, '选择通话'), nodes.callSelect,
     E('div', { 'class': 'as-buttons' }, [button('接听', 'answer', 'as-primary'), button('挂断', 'hangup', 'as-danger')]),
     nodes.callFeedback
    ])

   ]),
   E('footer', { 'class': 'as-footer' }, 'AirSIM for DJ4G · 开发预览版')
  ]);
  if (webphone) {
   browser = webphone.bindControls(current, nodes, buttons, refresh);
   root.appendChild(E('link', {rel:'stylesheet',href:L.resource('view/airsim/webphone.css')}));
  }
  refresh(current);
  var disposed = false;
  var checks = rpc.declare({object:'airsim',method:'selfcheck',expect:{},reject:true,nobatch:true});
  var checking=false, checked=0;
  function health() {
   if(checking || Date.now()-checked<60000 || disposed)return;
   checking=true; checked=Date.now();
   Promise.resolve().then(function(){return checks();}).then(function(reply){
    if(disposed)return;
    var items=reply && reply.checks || [];
    function show(key,name){
     var item=items.find(function(c){return c.name===name;});
     set(key,item ? item.detail : '状态未知');
    }
    show('diskHealth','录音存储');show('guardHealth','自动恢复');
    if(!browser)show('webHealth','网页电话');
   }).catch(function(){set('diskHealth','检查失败');set('guardHealth','检查失败');}).finally(function(){checking=false;});
  }
  health();
  var refreshPoll = function() {
   health();
   if (disposed || pending) return Promise.resolve();
   return getStatus().then(refresh).catch(function() { current = Object.assign({}, current, { calls: { available: false, error: '状态更新失败，通话操作已暂停' } }); syncCalls(current); message('error', '状态更新失败', '无法连接设备，请检查网络。'); });
  };
  poll.add(refreshPoll, browser ? 2 : 3);
  root.airsimDispose = function() { disposed = true; poll.remove(refreshPoll); if(browser)browser.dispose(); };
  if (embedded) {
   root.querySelector('.as-header').remove();
   root.querySelector('.as-footer').remove();
   root.classList.add('as-console', 'as-home-panel');
   root.setAttribute('aria-label', 'AirSIM 电话网关');
   root.appendChild(E('link', {rel:'stylesheet', href:L.resource('view/airsim/console.css')}));
   return appearance.apply(root);
  }
  return ui.decorate(root,'overview');
 },
 handleSaveApply: null,
 handleSave: null,
 handleReset: null
});
