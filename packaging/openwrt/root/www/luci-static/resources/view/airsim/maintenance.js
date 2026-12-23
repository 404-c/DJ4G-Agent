'use strict';
'require view';
'require rpc';
'require view.airsim.ui as ui';
'require view.airsim.manage as manage';

// 维护页：脱敏诊断 + 版本信息 + 系统信息 + 运行模式（AirSIM / 随行号）切换。
// 两个后端互斥：同一时间只能有一个占用模组语音路由，切换前检查通话状态。
var callRunMode = rpc.declare({ object: 'airsim', method: 'run_mode', expect: '' });
var setRunMode = rpc.declare({ object: 'airsim', method: 'run_mode_set', params: ['mode'], expect: {}, reject: true, nobatch: true });

return view.extend({
	load: function() {
		// 随行号模式下 DJ4G-Agent 不在，settings/status 会失败；这里兜底保证
		// 维护页仍能渲染，用户可以在浏览器里切回 AirSIM。
		return manage.load().catch(function() { return [null, {}]; }).then(function(d) {
			return callRunMode().then(function(m) {
				return { manageData: d, mode: m };
			}, function() {
				return { manageData: d, mode: null };
			});
		});
	},
	render: function(data) {
		var d = (data && data.manageData) || null;
		var mode = (data && data.mode) || null;
		var m = manage.render(d, 'maintenance');
		var s = (d && d[1]) || {};
		var info = ui.card('系统信息', [
			E('div', { 'class': 'as-row' }, [E('dt', {}, '产品'), E('dd', {}, String(s.product || 'AirSIM for DJ4G'))]),
			E('div', { 'class': 'as-row' }, [E('dt', {}, '模式'), E('dd', {}, String(s.mode || '未知'))]),
			E('div', { 'class': 'as-row' }, [E('dt', {}, '端口'), E('dd', {}, '配对 ' + (s.pairing_port || '-') + ' / 控制 ' + (s.control_port || '-') + ' / PCM ' + (s.pcm_port || '-'))]),
			E('div', { 'class': 'as-row' }, [E('dt', {}, '局域网地址'), E('dd', {}, String(s.lan_ip || '-'))]),
			E('p', { 'class': 'as-caption' }, '在线更新会短暂停止电话服务；本页其余信息只读展示与导出。')
		]);

		var cur = (mode && mode.mode) || 'unknown';
		var vendor = !!(mode && mode.vendor_available);
		var curLabel = cur === 'suixinghao' ? '随行号原厂后端' : (cur === 'airsim' ? 'AirSIM（DJ4G-Agent）' : '未知');
		var feedback = E('p', { 'class': 'as-caption' }, '');
		var switching = !!(mode && mode.switching);
		function switchTo(target, text) {
			if (switching || !action || action.disabled) return;
			if (!window.confirm(text)) return;
			switching = true; action.disabled = true;
			feedback.textContent = '正在核对空闲状态和目标服务，请勿重复点击…';
			setRunMode(target).then(function(res) {
				if (!res || res.ok !== true || res.mode !== target) throw new Error((res && res.error) || '切换结果未确认，请刷新核对');
				feedback.textContent = '已切换到 ' + (target === 'airsim' ? 'AirSIM' : '随行号') + '，3 秒后刷新页面…';
				setTimeout(function() { window.location.reload(); }, 3000);
			}).catch(function(e) {
				feedback.textContent = (e && e.message) || '切换结果未确认，请刷新核对';
				return callRunMode().then(function(current) {
					if (current && !current.switching && current.mode === cur) {
						switching = false; action.disabled = false;
					} else { feedback.textContent += ' 请刷新以核对当前模式。'; }
				}, function() { feedback.textContent = '暂时无法核对结果，请刷新页面。'; });
			});
		}
		// 只保留一个主操作：切到“另一个”模式。当前模式用文字展示，避免把
		// 禁用按钮画成主按钮、让用户以为可以点。
		var action = null;
		if (cur === 'suixinghao') {
			action = E('button', {
				type: 'button', 'class': 'as-button as-primary',
				click: function() { switchTo('airsim', '切到 AirSIM 模式会停止随行号后端，确定继续？'); }
			}, '切到 AirSIM');
		} else if (cur === 'airsim') {
			action = E('button', {
				type: 'button', 'class': 'as-button as-primary',
				disabled: vendor ? null : 'disabled',
				click: function() { if (vendor) switchTo('suixinghao', '切到随行号模式会停止 AirSIM 电话服务，确定继续？'); }
			}, vendor ? '切到随行号' : '随行号组件未安装');
		} else {
			action = E('button', { type: 'button', 'class': 'as-button as-secondary', disabled: 'disabled' }, '模式状态未知，请刷新页面');
		}
		if (switching) { action.disabled = true; feedback.textContent = '正在切换，请稍后刷新'; }
		var modeCard = ui.card('运行模式', [
			E('p', {}, '当前模式：' + curLabel),
			E('p', { 'class': 'as-caption' }, cur === 'airsim'
				? '点下面的按钮可以切换到随行号原厂后端。通话或短信提交期间请勿切换。'
				: '点下面的按钮可以切换回 AirSIM 后端。通话或短信提交期间请勿切换。'),
			E('div', { 'class': 'as-buttons' }, [action]),
			feedback
		]);

		return ui.page('maintenance', '诊断与版本。', '导出脱敏诊断、查看当前版本与运行信息，或切换运行模式。', [
			modeCard, m.update, m.diagnostics, info
		]);
	},
	handleSaveApply: null, handleSave: null, handleReset: null
});
