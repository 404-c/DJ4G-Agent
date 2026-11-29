'use strict';
'require view';
'require rpc';
'require view.airsim.ui as ui';

var listRec = rpc.declare({ object: 'airsim', method: 'recordings_list', expect: {}, reject: true, nobatch: true });
var delRec = rpc.declare({ object: 'airsim', method: 'recordings_delete', params: ['name'], expect: {}, reject: true, nobatch: true });
var delAllRec = rpc.declare({ object: 'airsim', method: 'recordings_delete_all', expect: {}, reject: true, nobatch: true });

function fmtSize(n) {
	n = Number(n) || 0;
	if (n > 1048576) return (n / 1048576).toFixed(1) + ' MB';
	if (n > 1024) return Math.round(n / 1024) + ' KB';
	return n + ' B';
}
function fmtDur(s) {
	s = Number(s) || 0;
	var m = Math.floor(s / 60), sec = s % 60;
	return (m ? m + ' 分 ' : '') + sec + ' 秒';
}
function fmtTime(t) {
	t = Number(t) || 0;
	var d = new Date(t * 1000);
	if (!t || isNaN(d.getTime())) return '未知';
	function p(x) { return (x < 10 ? '0' : '') + x; }
	return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':' + p(d.getMinutes());
}

var BTN = 'as-button as-secondary';
var BTN_STYLE = 'padding:4px 12px;white-space:nowrap;font-size:13px;line-height:1.6';

return view.extend({
	load: function() { return listRec().catch(function() { return { ok: false, files: [] }; }); },
	render: function(data) {
		var files = (data && data.files) || [];
		var base = (data && data.base) || '', token = (data && data.token) || '';
		function urlFor(name) { return base + '/' + encodeURIComponent(name) + '?t=' + encodeURIComponent(token); }
		var selected = {};
		var body = E('div');
		var toolbar = E('div', { 'class': 'as-buttons', style: 'margin-bottom:10px;align-items:center;gap:8px' });
		var summary = E('p', { 'class': 'as-caption', style: 'margin:0 0 8px' });

		function selectedNames() {
			return files.filter(function(f) { return selected[f.name]; }).map(function(f) { return f.name; });
		}
		function paintToolbar() {
			toolbar.replaceChildren();
			var n = selectedNames().length;
			var all = files.length > 0 && n === files.length;
			var delSel = E('button', { type: 'button', 'class': BTN, style: BTN_STYLE, click: async function() {
				var names = selectedNames();
				if (!names.length) return;
				if (!window.confirm('删除选中的 ' + names.length + ' 个录音？\n删除后不可恢复。')) return;
				try {
					for (var i = 0; i < names.length; i++) await delRec(names[i]);
					var drop = {}; names.forEach(function(x) { drop[x] = true; });
					files = files.filter(function(f) { return !drop[f.name]; });
					selected = {};
					paint();
				} catch (e) { window.alert('删除失败：' + (e.message || '未知错误')); }
			} }, '删除选中' + (n ? '（' + n + '）' : ''));
			var clear = E('button', { type: 'button', 'class': BTN, style: BTN_STYLE + ';color:#ff6b6b', click: async function() {
				if (!files.length) return;
				if (!window.confirm('清空全部 ' + files.length + ' 个录音（' + fmtSize(files.reduce(function(a, f) { return a + f.size; }, 0)) + '）？\n此操作不可恢复。')) return;
				try { await delAllRec(); files = []; selected = {}; paint(); }
				catch (e) { window.alert('清空失败：' + (e.message || '未知错误')); }
			} }, '清空全部');
			var allBtn = E('button', { type: 'button', 'class': BTN, style: BTN_STYLE, click: function() {
				if (all) selected = {};
				else files.forEach(function(f) { selected[f.name] = true; });
				paint();
			} }, all ? '取消全选' : '全选');
			toolbar.appendChild(allBtn);
			toolbar.appendChild(delSel);
			toolbar.appendChild(clear);
			delSel.disabled = !n;
			clear.disabled = !files.length;
			summary.textContent = '共 ' + files.length + ' 个 · ' + fmtSize(files.reduce(function(a, f) { return a + f.size; }, 0)) + (n ? ' · 已选 ' + n + ' 个' : '');
		}
		function paint() {
			body.replaceChildren();
			paintToolbar();
			body.appendChild(toolbar);
			body.appendChild(summary);
			if (!files.length) {
				body.appendChild(E('p', { 'class': 'as-caption' }, '暂无录音。'));
				return;
			}
			var rows = files.map(function(f) {
				var cb = E('input', { type: 'checkbox', style: 'width:16px;height:16px', checked: selected[f.name] ? 'checked' : null,
					change: function() { selected[f.name] = cb.checked; paintToolbar(); } });
				var del = E('button', { type: 'button', 'class': BTN, style: BTN_STYLE, click: async function() {
					if (!window.confirm('删除录音 ' + f.name + '？\n删除后不可恢复。')) return;
					try {
						await delRec(f.name);
						files = files.filter(function(x) { return x.name !== f.name; });
						delete selected[f.name];
						paint();
					} catch (e) { window.alert('删除失败：' + (e.message || '未知错误')); }
				} }, '删除');
				var url = urlFor(f.name);
				return E('tr', {}, [
					E('td', { style: 'width:32px' }, [cb]),
					E('td', {}, fmtTime(f.mtime)),
					E('td', {}, fmtDur(f.duration_s)),
					E('td', {}, fmtSize(f.size)),
					E('td', { style: 'white-space:nowrap' }, [
						E('audio', { controls: 'controls', preload: 'none', src: url, style: 'height:30px;max-width:220px;vertical-align:middle;margin-right:8px' }),
						E('a', { 'class': BTN, style: BTN_STYLE, href: url, download: f.name }, '下载'), ' ', del
					])
				]);
			});
			body.appendChild(E('table', { 'class': 'as-table', style: 'width:100%' }, [
				E('thead', {}, [E('tr', {}, [E('th', {}, ''), E('th', {}, '时间'), E('th', {}, '时长'), E('th', {}, '大小'), E('th', {}, '试听 / 下载 / 删除')])]),
				E('tbody', {}, rows)
			]));
		}
		paint();
		return ui.page('recordings', '录音，一拨就存。', '通话录音保存在设备本地；支持单条、多选和清空。', [
			ui.card('本机录音', [body, E('p', { 'class': 'as-caption' }, '试听/下载走设备本地通道（带随机令牌、仅局域网），删除不可恢复。')])
		]);
	},
	handleSaveApply: null,
	handleSave: null,
	handleReset: null
});
