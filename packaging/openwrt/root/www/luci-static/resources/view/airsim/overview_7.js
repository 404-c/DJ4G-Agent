'use strict';
'require view';
'require rpc';
'require view.airsim.ui as ui';
'require view.airsim.appearance as appearance';
'require view.airsim.overview_panel_4 as panel';

var pairClients = rpc.declare({ object: 'airsim', method: 'pair_clients', expect: {}, reject: true, nobatch: true });
var pairRemove = rpc.declare({ object: 'airsim', method: 'pair_remove', params: ['id'], expect: {}, reject: true, nobatch: true });
var devRead = rpc.declare({ object: 'airsim', method: 'device_read', params: ['config'], expect: {}, reject: true, nobatch: true });
var devWrite = rpc.declare({ object: 'airsim', method: 'device_write', params: ['config'], expect: {}, reject: true, nobatch: true });
var read = function (action) { return devRead(JSON.stringify({ action: action })); };
var write = function (action, fields) { return devWrite(JSON.stringify(Object.assign({ action: action }, fields || {}))); };


function appearanceCard() {
	var state = appearance.get(), message = E('p', { 'role': 'status', 'class': 'as-caption' }, '外观与显示偏好仅保存在当前浏览器。');
	function segments(key, options) {
		var buttons = [], group = E('div', { 'class': 'as-segments', 'role': 'group', 'aria-label': { theme: '模式', density: '界面密度', transparency: '卡片背景' }[key] });
		options.forEach(function (opt) {
			var button = E('button', { type: 'button', 'aria-pressed': String(state[key] === opt[0]), click: function () {
				try {
					var next = {}; next[key] = opt[0]; appearance.update(next);
					buttons.forEach(function (b, i) { b.setAttribute('aria-pressed', String(options[i][0] === opt[0])); });
					message.textContent = '已保存到当前浏览器。';
				} catch (_) { message.textContent = '当前浏览器不能保存偏好，原设置保留。'; }
			} }, opt[1]);
			buttons.push(button); group.appendChild(button);
		});
		return group;
	}
	return ui.card('页面外观', [
		E('p', { 'class': 'as-caption' }, '跟随系统时，手机与电脑切换深色，这里也会一起变化。'),
		E('p', { 'class': 'as-field-label' }, '模式'), segments('theme', [['system', '跟随系统'], ['light', '浅色'], ['dark', '深色']]),
		E('p', { 'class': 'as-field-label' }, '界面密度'), segments('density', [['comfortable', '舒适'], ['compact', '紧凑']]),
		E('p', { 'class': 'as-field-label' }, '卡片背景'), segments('transparency', [[true, '玻璃模糊'], [false, '纯色背景']]),
		message
	]);
}

function clientsCard() {
	return ui.card('客户端', [
		E('p', { 'class': 'as-copy' }, '查看、刷新与移除已配对设备。'),
		E('div', { 'class': 'as-buttons' }, [
			E('a', { 'class': 'as-button as-secondary', href: L.url('admin/services/airsim/clients') }, '管理已配对客户端')
		]),
		E('p', { 'class': 'as-caption' }, '移除后对方需要重新输入配对码。')
	]);
}

function volumeCard() {
	var dl = E('input', { type: 'range', min: '0', max: '12', step: '1', value: '0', style: 'width:100%' });
	var ul = E('input', { type: 'range', min: '0', max: '12', step: '1', value: '0', style: 'width:100%' });
	var dlv = E('output', {}, '0 dB'), ulv = E('output', {}, '0 dB');
	var msg = E('p', { 'class': 'as-caption' }, '读取中…');
	dl.oninput = function () { dlv.textContent = dl.value + ' dB'; };
	ul.oninput = function () { ulv.textContent = ul.value + ' dB'; };
	async function load() {
		try {
			var r = await read('pcm_gain');
			if (r && r.settings) { dl.value = r.settings.downlink_gain_db; ul.value = r.settings.uplink_gain_db; }
			dlv.textContent = dl.value + ' dB'; ulv.textContent = ul.value + ' dB'; msg.textContent = '已读取设备音量。';
		} catch (e) { msg.textContent = '读取失败：' + (e.message || '未知'); }
	}
	async function save() {
		msg.textContent = '正在保存…';
		try {
			var r = await write('pcm_gain_save', { payload: JSON.stringify({ downlink_gain_db: Number(dl.value), uplink_gain_db: Number(ul.value) }) });
			msg.textContent = (r && r.message) || '已保存';
		} catch (e) { msg.textContent = '保存失败：' + (e.message || '未知'); }
	}
	load();
	return ui.card('通话声音', [
		E('p', { 'class': 'as-field-label' }, '我听对方（下行）'), dl, dlv,
		E('p', { 'class': 'as-field-label' }, '对方听我（上行）'), ul, ulv,
		E('div', { 'class': 'as-buttons' }, [
			E('button', { type: 'button', 'class': 'as-button as-primary', click: save }, '保存音量'),
			E('button', { type: 'button', 'class': 'as-button as-secondary', click: function () { dl.value = 0; ul.value = 0; dlv.textContent = '0 dB'; ulv.textContent = '0 dB'; msg.textContent = '已选择原音量，点“保存音量”写入设备。'; } }, '恢复原音量'),
			E('button', { type: 'button', 'class': 'as-button as-secondary', click: function () { load(); } }, '重新读取')
		]),
		msg
	]);
}

return view.extend({
	load: function () { return panel.load(); },
	render: function (data) {
		var root = panel.render(data);
		var layout = root.querySelector('.as-layout');
		if (layout) {
			layout.appendChild(volumeCard());
			layout.appendChild(appearanceCard());
			var title = function (s) { return String(((s.querySelector('h3') || {}).textContent || '')).trim(); };
			var rightTitles = ['设备状态', '通话声音', '页面外观'];
			var leftCol = E('div', { 'class': 'as-col' }), rightCol = E('div', { 'class': 'as-col' });
			Array.prototype.slice.call(layout.querySelectorAll('section')).forEach(function (sec) {
				(sec.style.width = '100%');
				(sec.style.boxSizing = 'border-box');
				if (rightTitles.indexOf(title(sec)) >= 0) rightCol.appendChild(sec); else leftCol.appendChild(sec);
			});
			layout.style.display = 'flex';
			layout.style.gap = '16px';
			layout.style.alignItems = 'flex-start';
			[leftCol, rightCol].forEach(function (col) {
				col.style.flex = '0 0 calc(50% - 8px)';
				col.style.width = 'calc(50% - 8px)';
				col.style.display = 'flex';
				col.style.flexDirection = 'column';
				col.style.gap = '16px';
				col.style.minWidth = '0';
				Array.prototype.forEach.call(col.children, function (sec, i) { sec.style.order = String(i + 1); });
			});
			layout.replaceChildren(leftCol, rightCol);
		}
		return root;
	},
	unload: function () { if (this._panel) this._panel.airsimDispose(); },
	handleSaveApply: null, handleSave: null, handleReset: null
});
