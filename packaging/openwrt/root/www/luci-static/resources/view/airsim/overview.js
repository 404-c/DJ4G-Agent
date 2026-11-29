'use strict';
'require view';
'require rpc';
'require view.airsim.ui as ui';
'require view.airsim.appearance as appearance';
'require view.airsim.overview_panel as panel';

var pairClients = rpc.declare({ object: 'airsim', method: 'pair_clients', expect: {}, reject: true, nobatch: true });
var pairRemove = rpc.declare({ object: 'airsim', method: 'pair_remove', params: ['id'], expect: {}, reject: true, nobatch: true });
var devRead = rpc.declare({ object: 'airsim', method: 'device_read', params: ['config'], expect: {}, reject: true, nobatch: true });
var devWrite = rpc.declare({ object: 'airsim', method: 'device_write', params: ['config'], expect: {}, reject: true, nobatch: true });
var read = function (action) { return devRead(JSON.stringify({ action: action })); };
var write = function (action, fields) { return devWrite(JSON.stringify(Object.assign({ action: action }, fields || {}))); };

function clientsCard() {
	var list = E('div'), hint = E('p', { 'class': 'as-caption' }, '加载中…');
	function paint(items) {
		list.replaceChildren();
		if (!items.length) { list.appendChild(E('p', { 'class': 'as-caption' }, '暂无已配对客户端。')); return; }
		items.forEach(function (c) {
			list.appendChild(E('div', { 'class': 'as-row' }, [
				E('dt', {}, String(c.id).slice(0, 12) + '…'),
				E('dd', {}, [E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:2px 10px', click: async function () {
					if (!window.confirm('移除这个配对？该设备需要重新配对。')) return;
					try { await pairRemove(c.id); load(); } catch (e) { window.alert('移除失败：' + (e.message || '错误')); }
				} }, '移除')])
			]));
		});
	}
	async function load() {
		try { var r = await pairClients(); paint((r && r.clients) || []); hint.textContent = ''; }
		catch (e) { hint.textContent = '读取失败：' + (e.message || '未知'); }
	}
	load();
	return ui.card('客户端', [list, hint, E('p', { 'class': 'as-caption' }, '只显示配对指纹；移除后对方需重新输入配对码。')]);
}

function volumeCard() {
	var dl = E('input', { type: 'range', min: '0', max: '12', step: '1', value: '0', style: 'width:100%' });
	var ul = E('input', { type: 'range', min: '0', max: '12', step: '1', value: '0', style: 'width:100%' });
	var dlv = E('output', {}, '0 dB'), ulv = E('output', {}, '0 dB');
	var msg = E('p', { 'class': 'as-caption' }, '读取中…');
	var nowLine = E('p', { 'class': 'as-caption' }, '当前生效：读取中…');
	dl.oninput = function () { dlv.textContent = dl.value + ' dB'; };
	ul.oninput = function () { ulv.textContent = ul.value + ' dB'; };
	async function load() {
		try {
			var r = await read('pcm_gain');
			if (r && r.settings) { dl.value = r.settings.downlink_gain_db; ul.value = r.settings.uplink_gain_db; }
			dlv.textContent = dl.value + ' dB'; ulv.textContent = ul.value + ' dB';
			nowLine.textContent = '当前生效：下行 +' + dl.value + ' dB / 上行 +' + ul.value + ' dB。';
			msg.textContent = '已读取设备音量。';
		} catch (e) { msg.textContent = '读取失败：' + (e.message || '未知'); }
	}
	async function save() {
		msg.textContent = '正在保存…';
		try {
			var r = await write('pcm_gain_save', { payload: JSON.stringify({ downlink_gain_db: Number(dl.value), uplink_gain_db: Number(ul.value) }) });
			msg.textContent = (r && r.message) || '已保存';
			nowLine.textContent = '当前生效：下行 +' + dl.value + ' dB / 上行 +' + ul.value + ' dB（重启后应用）。';
		} catch (e) { msg.textContent = '保存失败：' + (e.message || '未知'); }
	}
	load();
	return ui.card('通话声音', [
		E('p', { 'class': 'as-field-label' }, '我听对方（下行）'), dl, dlv,
		E('p', { 'class': 'as-field-label' }, '对方听我（上行）'), ul, ulv,
		E('div', { 'class': 'as-buttons' }, [E('button', { type: 'button', 'class': 'as-button as-primary', click: save }, '保存音量')]),
		nowLine,
		E('p', { 'class': 'as-caption' }, '保存后自动重启电话网关（约 10 秒）立即生效；通话中保存则下一通生效。'),
		E('p', { 'class': 'as-caption' }, '下行影响你听对方（含运营商提示音），上行影响对方听你。'),
		msg
	]);
}

return view.extend({
	load: function () { return panel.load(); },
	render: function (data) {
		var root = panel.render(data);
		var layout = root.querySelector('.as-layout');
		if (layout) {
			layout.appendChild(clientsCard());
			layout.appendChild(volumeCard());
			layout.appendChild(appearance.controls());
			var title = function (s) { return String(((s.querySelector('h3') || {}).textContent || '')).trim(); };
			var leftCol = E('div', { 'class': 'as-col' }), rightCol = E('div', { 'class': 'as-col' });
			var rightTitles = ['设备状态', '通话声音', '页面外观'];
			var sections = Array.prototype.slice.call(layout.querySelectorAll('section'));
			sections.forEach(function (s) {
				if (rightTitles.indexOf(title(s)) >= 0) rightCol.appendChild(s);
				else leftCol.appendChild(s);
			});
			layout.style.display = 'flex';
			layout.style.gap = '16px';
			layout.style.alignItems = 'flex-start';
			[leftCol, rightCol].forEach(function (col) {
				col.style.flex = '0 0 calc(50% - 8px)';
				col.style.width = 'calc(50% - 8px)';
				col.style.minWidth = '0';
				col.style.display = 'flex';
				col.style.flexDirection = 'column';
				col.style.gap = '16px';
				Array.prototype.forEach.call(col.children, function (s, i) { s.style.order = String(i + 1); });
			});
			layout.classList.add('as-masonry');
			layout.replaceChildren(leftCol, rightCol);
		}
		return root;
	},
	unload: function () { if (this._panel) this._panel.airsimDispose(); },
	handleSaveApply: null, handleSave: null, handleReset: null
});
