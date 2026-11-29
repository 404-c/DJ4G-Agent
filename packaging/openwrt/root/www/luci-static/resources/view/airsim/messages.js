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
	var files = [], selected = {}, body = E('div'), hint = E('p', { 'class': 'as-caption' }, ''), filter = '';
	var base = '', token = '';
	function urlFor(n) { return base + '/' + n.split('/').map(encodeURIComponent).join('/') + '?t=' + encodeURIComponent(token); }
	function selNames() { return files.filter(function (f) { return selected[f.name]; }).map(function (f) { return f.name; }); }
	function paint() {
		body.replaceChildren();
		var n = selNames().length;
		var all = files.length > 0 && n === files.length;
		var bar = E('div', { 'class': 'as-buttons' }, [
			E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px', click: function () {
				if (all) selected = {}; else files.forEach(function (f) { selected[f.name] = true; }); paint();
			} }, all ? '取消全选' : '全选'),
			E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px', disabled: n ? null : 'disabled', click: async function () {
				var names = selNames();
				if (!names.length || !window.confirm('删除选中的 ' + names.length + ' 个录音？不可恢复。')) return;
				try { for (var i = 0; i < names.length; i++) await delRec(names[i]); files = files.filter(function (f) { return names.indexOf(f.name) < 0; }); selected = {}; paint(); }
				catch (e) { window.alert('删除失败：' + (e.message || '错误')); }
			} }, '删除选中' + (n ? '（' + n + '）' : '')),
			E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px;color:#ff6b6b', disabled: files.length ? null : 'disabled', click: async function () {
				if (!files.length || !window.confirm('清空全部 ' + files.length + ' 个录音？不可恢复。')) return;
				try { await delAllRec(); files = []; selected = {}; paint(); } catch (e) { window.alert('清空失败：' + (e.message || '错误')); }
			} }, '清空全部'),
			E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px', click: function () { load(); } }, '刷新')
		]);
		body.appendChild(bar);
		body.appendChild(E('input', { type: 'text', placeholder: '按号码 / 时间 / 呼入呼出筛选，如 1556 或 00:05', style: 'width:100%;margin:8px 0;padding:6px 10px', value: filter, input: function (e) { filter = String(e.target.value || '').toLowerCase(); paint(); } }));
		body.appendChild(E('p', { 'class': 'as-caption' }, '共 ' + files.length + ' 个 · ' + fmtSize(files.reduce(function (a, f) { return a + f.size; }, 0)) + (n ? ' · 已选 ' + n + ' 个' : '')));
		if (!files.length) { body.appendChild(E('p', { 'class': 'as-caption' }, '暂无录音。')); return; }
		var shown = files.filter(function (f) { return !filter || (f.name + ' ' + fmtTime(f.mtime)).toLowerCase().indexOf(filter) >= 0; });
		if (!shown.length) { body.appendChild(E('p', { 'class': 'as-caption' }, '没有匹配的录音。')); return; }
		var rows = shown.map(function (f) {
			var cb = E('input', { type: 'checkbox', checked: selected[f.name] ? 'checked' : null, change: function () { selected[f.name] = cb.checked; paint(); } });
			return E('tr', {}, [
				E('td', { style: 'width:28px' }, [cb]),
				E('td', { style: 'white-space:nowrap' }, fmtTime(f.mtime)),
				E('td', {}, fmtDur(f.duration_s)),
				E('td', {}, fmtSize(f.size)),
				E('td', { style: 'white-space:nowrap' }, [
					E('audio', { controls: 'controls', preload: 'none', src: urlFor(f.name), style: 'height:28px;max-width:200px;vertical-align:middle;margin-right:6px' }),
					E('a', { 'class': 'as-button as-secondary', style: 'padding:2px 10px', href: urlFor(f.name), download: f.name.split('/').pop() }, '下载'), ' ',
					E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:2px 10px', click: async function () {
						if (!window.confirm('删除 ' + f.name + '？')) return;
						try { await delRec(f.name); files = files.filter(function (x) { return x.name !== f.name; }); delete selected[f.name]; paint(); } catch (e) { window.alert('删除失败：' + (e.message || '错误')); }
					} }, '删除')
				])
			]);
		});
		body.appendChild(E('table', { 'class': 'as-table', style: 'width:100%' }, [
			E('thead', {}, [E('tr', {}, [E('th', {}, ''), E('th', {}, '时间'), E('th', {}, '时长'), E('th', {}, '大小'), E('th', {}, '试听 / 下载 / 删除')])]),
			E('tbody', {}, rows)
		]));
	}
	async function load() {
		try { var r = await listRec(); files = (r && r.files) || []; base = (r && r.base) || ''; token = (r && r.token) || ''; paint(); }
		catch (e) { hint.textContent = '录音读取失败：' + (e.message || '未知'); }
	}
	load();
	return ui.card('录音', [body, hint, E('p', { 'class': 'as-caption' }, '试听/下载走设备局域网通道（带随机令牌）；删除不可恢复。')]);
}

return view.extend({
	render: function() {
		var parts = sms.render(true);
		return ui.page('messages', '短信与录音。', '查看/发送短信，管理设备上的通话录音。', [parts.compose, parts.inbox, recordingsCard()]);
	},
	handleSaveApply: null, handleSave: null, handleReset: null
});
