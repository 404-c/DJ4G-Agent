'use strict';
'require view';
'require view.airsim.ui as ui';
'require rpc';
'require view.airsim.sms as sms';

var listRec = rpc.declare({ object: 'airsim', method: 'recordings_list', expect: {}, reject: true, nobatch: true });
var delRec = rpc.declare({ object: 'airsim', method: 'recordings_delete', params: ['name'], expect: {}, reject: true, nobatch: true });
var delAllRec = rpc.declare({ object: 'airsim', method: 'recordings_delete_all', expect: {}, reject: true, nobatch: true });

function fmtSize(n) { n = Number(n) || 0; return n > 1048576 ? (n / 1048576).toFixed(1) + ' MB' : (n > 1024 ? Math.round(n / 1024) + ' KB' : n + ' B'); }
function fmtDur(s) { s = Number(s) || 0; var m = Math.floor(s / 60); return (m ? m + ' 分 ' : '') + (s % 60) + ' 秒'; }
function fmtTime(t) { t = Number(t) || 0; if (!t) return '未知'; var d = new Date(t * 1000); function p(x) { return (x < 10 ? '0' : '') + x; } return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':' + p(d.getMinutes()); }

function recordingsCard() {
	var files = [], body = E('div'), hint = E('p', { 'class': 'as-caption' }, '加载中…');
	function paint() {
		body.replaceChildren();
		var bar = E('div', { 'class': 'as-buttons' }, [
			E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px', click: function() { load(); } }, '刷新'),
			E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px;color:#ff6b6b', disabled: files.length ? null : 'disabled', click: async function() {
				if (!files.length || !window.confirm('清空全部 ' + files.length + ' 个录音？不可恢复。')) return;
				try { await delAllRec(); files = []; paint(); } catch (e) { window.alert('清空失败：' + (e.message || '错误')); }
			} }, '清空全部')
		]);
		body.appendChild(bar);
		body.appendChild(E('p', { 'class': 'as-caption' }, '共 ' + files.length + ' 个 · ' + fmtSize(files.reduce(function(a, f) { return a + f.size; }, 0))));
		if (!files.length) { body.appendChild(E('p', { 'class': 'as-caption' }, '暂无录音。')); return; }
		body.appendChild(E('table', { 'class': 'as-table', style: 'width:100%' }, [
			E('thead', {}, [E('tr', {}, ['时间', '时长', '大小', ''].map(function(h) { return E('th', {}, h); }))]),
			E('tbody', {}, files.map(function(f) {
				return E('tr', {}, [
					E('td', {}, fmtTime(f.mtime)), E('td', {}, fmtDur(f.duration_s)), E('td', {}, fmtSize(f.size)),
					E('td', { style: 'white-space:nowrap' }, [E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:2px 10px', click: async function() {
						if (!window.confirm('删除录音 ' + f.name + '？')) return;
						try { await delRec(f.name); files = files.filter(function(x) { return x.name !== f.name; }); paint(); }
						catch (e) { window.alert('删除失败：' + (e.message || '错误')); }
					} }, '删除')])
				]);
			}))
		]));
	}
	async function load() {
		hint.textContent = '';
		try { var r = await listRec(); files = (r && r.files) || []; paint(); }
		catch (e) { hint.textContent = '录音读取失败：' + (e.message || '未知'); }
	}
	load();
	return ui.card('录音', [body, hint]);
}

return view.extend({
	render: function() {
		var parts = sms.render(true);
		return ui.page('messages', '短信与录音。', '查看/发送短信，管理设备上的通话录音。', [parts.compose, parts.inbox, recordingsCard()]);
	},
	handleSaveApply: null, handleSave: null, handleReset: null
});
