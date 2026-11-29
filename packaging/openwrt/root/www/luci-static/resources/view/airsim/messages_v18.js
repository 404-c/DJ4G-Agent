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

function groupCalls(list) {
	var map = {};
	list.forEach(function (f) {
		var parts = f.name.split('/');
		var dir = parts.length > 1 ? parts.slice(0, -1).join('/') : '';
		var base = parts[parts.length - 1];
		var stem = base.replace(/\.wav$/, '').replace(/-(local|remote)$/, '');
		var key = dir + '/' + stem;
		var g = map[key];
		if (!g) { g = map[key] = { key: key, dir: dir, stem: stem, time: f.mtime, size: 0, merged: '', count: 0 }; }
		g.size += Number(f.size) || 0; g.count++;
		if (f.mtime > g.time) g.time = f.mtime;
		if (!/-(local|remote)\.wav$/.test(base)) g.merged = f.name;
	});
	return Object.keys(map).map(function (k) { return map[k]; }).sort(function (a, b) { return b.time - a.time; });
}

function recordingsCard() {
	var files = [], calls = [], selected = {}, body = E('div'), hint = E('p', { 'class': 'as-caption' }, ''), filter = '';
	var base = '', token = '', page = 1, PER = 20;
	function urlFor(n) { return base + '/' + n.split('/').map(encodeURIComponent).join('/') + '?t=' + encodeURIComponent(token); }
	function dirTag(stem) { if (/-in-/.test(stem)) return '呼入'; if (/-out-/.test(stem)) return '呼出'; return '通话'; }
	function numberTag(stem) { var m = /-(?:in|out)-(\d+)/.exec(stem); return m ? m[1] : '—'; }
	function selKeys() { return calls.filter(function (c) { return selected[c.key]; }).map(function (c) { return c.merged || (c.dir + '/' + c.stem + '.wav'); }); }
	function matched() { return calls.filter(function (c) { return !filter || (c.stem + ' ' + fmtTime(c.time)).toLowerCase().indexOf(filter) >= 0; }); }
	function pageRows() { var sh = matched(); var pages = Math.max(1, Math.ceil(sh.length / PER)); if (page > pages) page = pages; return sh.slice((page - 1) * PER, page * PER); }
	function paint() {
		body.replaceChildren();
		var n = selKeys().length, pr = pageRows(), all = pr.length > 0 && pr.every(function (c) { return selected[c.key]; });
		var pages = Math.max(1, Math.ceil(matched().length / PER));
		body.appendChild(E('div', { 'class': 'as-buttons' }, [
			E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px', click: function () {
				if (all) pr.forEach(function (c) { delete selected[c.key]; });
				else pr.forEach(function (c) { selected[c.key] = true; });
				paint();
			} }, all ? '取消全选' : '全选本页'),
			E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px', disabled: n ? null : 'disabled', click: async function () {
				var names = selKeys();
				if (!names.length || !window.confirm('删除选中的 ' + names.length + ' 通录音（含分轨）？不可恢复。')) return;
				try { for (var i = 0; i < names.length; i++) await delRec(names[i]); load(); }
				catch (e) { window.alert('删除失败：' + (e.message || '错误')); }
			} }, '删除选中' + (n ? '（' + n + '）' : '')),
			E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px;color:#ff6b6b', disabled: calls.length ? null : 'disabled', click: async function () {
				if (!calls.length || !window.confirm('清空全部 ' + calls.length + ' 通录音？不可恢复。')) return;
				try { await delAllRec(); load(); } catch (e) { window.alert('清空失败：' + (e.message || '错误')); }
			} }, '清空全部'),
			E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px', click: function () { load(); } }, '刷新')
		]));
		body.appendChild(E('input', { type: 'text', placeholder: '按号码 / 时间 / 呼入呼出筛选，如 1556 或 00:05', style: 'width:100%;margin:8px 0;padding:6px 10px', input: function (e) { filter = String(e.target.value || '').toLowerCase(); page = 1; paint(); } }));
		body.appendChild(E('p', { 'class': 'as-caption' }, '共 ' + calls.length + ' 通 · ' + fmtSize(files.reduce(function (a, f) { return a + Number(f.size || 0); }, 0)) + (n ? ' · 已选 ' + n + ' 通' : '') + (filter ? ' · 匹配 ' + matched().length + ' 通' : '')));
		if (!pr.length) { body.appendChild(E('p', { 'class': 'as-caption' }, '暂无录音。')); return; }
		var rows = pr.map(function (c) {
			var merged = c.merged || (c.dir + '/' + c.stem + '.wav');
			var cb = E('input', { type: 'checkbox', checked: selected[c.key] ? 'checked' : null, change: function () { selected[c.key] = cb.checked; paint(); } });
			return E('tr', {}, [
				E('td', {}, [cb]),
				E('td', { style: 'white-space:nowrap' }, fmtTime(c.time)),
				E('td', { style: 'white-space:nowrap' }, [E('span', { style: 'margin-right:6px;padding:1px 6px;border-radius:6px;background:#eef3ff;color:#2463eb;font-size:12px' }, dirTag(c.stem)), E('span', {}, numberTag(c.stem))]),
				E('td', { style: 'white-space:nowrap' }, fmtSize(c.size)),
				E('td', {}, (function () {
					var audio = E('audio', { preload: 'metadata' });
					var btn = E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'width:32px;padding:0 0 2px' }, '▶');
					var bar = E('input', { type: 'range', min: 0, max: 1000, value: 0, style: 'width:110px' });
					var t = E('span', { 'class': 'as-caption' }, '00:00');
					function fmt(s) { s = Math.floor(s || 0); var m = Math.floor(s / 60), r = s % 60; return (m < 10 ? '0' : '') + m + ':' + (r < 10 ? '0' : '') + r; }
					var sel = E('select', { style: 'height:30px;border-radius:6px;padding:0 4px;font-size:13px;max-width:76px' }, [
						E('option', { value: '.wav' }, '合并'), E('option', { value: '-local.wav' }, '本机'), E('option', { value: '-remote.wav' }, '远端')
					]);
					audio.src = urlFor(merged);
					audio.addEventListener('loadedmetadata', function () { t.textContent = '00:00 / ' + fmt(audio.duration); });
					audio.addEventListener('timeupdate', function () { if (audio.duration) { bar.value = Math.round(audio.currentTime / audio.duration * 1000); t.textContent = fmt(audio.currentTime) + ' / ' + fmt(audio.duration); } });
					audio.addEventListener('ended', function () { btn.textContent = '▶'; });
					btn.addEventListener('click', function () { if (audio.paused) { audio.play(); btn.textContent = '❚❚'; } else { audio.pause(); btn.textContent = '▶'; } });
					bar.addEventListener('input', function () { if (audio.duration) audio.currentTime = bar.value / 1000 * audio.duration; });
					sel.addEventListener('change', function () { audio.src = urlFor((c.dir ? c.dir + '/' : '') + c.stem + sel.value); audio.load(); btn.textContent = '▶'; });
					return [E('div', { style: 'display:flex;align-items:center;gap:6px' }, [sel, btn, bar, t])];
				})()),
				E('td', { style: 'white-space:nowrap' }, [E('a', { 'class': 'as-button as-secondary', style: 'padding:4px 12px', href: urlFor(merged), download: c.stem + '.wav' }, '下载')]),
				E('td', { style: 'white-space:nowrap' }, [E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px', click: async function () {
					if (!window.confirm('删除 ' + c.stem + '（含本地/远端）？')) return;
					try { await delRec(merged); load(); } catch (e) { window.alert('删除失败：' + (e.message || '错误')); }
				} }, '删除')])
			]);
		});
		body.appendChild(E('table', { 'class': 'as-table', style: 'width:100%' }, [
			E('thead', {}, [E('tr', {}, [E('th', {}, ''), E('th', {}, '时间'), E('th', {}, '号码'), E('th', {}, '大小'), E('th', {}, '试听'), E('th', {}, '下载'), E('th', {}, '删除')])]),
			E('tbody', {}, rows)
		]));
		body.appendChild(E('div', { 'class': 'as-buttons', style: 'align-items:center' }, [
			E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px', disabled: page <= 1 ? 'disabled' : null, click: function () { page--; paint(); } }, '上一页'),
			E('span', { 'class': 'as-caption', style: 'margin:0 10px' }, '第 ' + page + ' / ' + pages + ' 页'),
			E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px', disabled: page >= pages ? 'disabled' : null, click: function () { page++; paint(); } }, '下一页')
		]));
	}
	async function load() {
		try { var r = await listRec(); files = (r && r.files) || []; base = (r && r.base) || ''; token = (r && r.token) || ''; calls = groupCalls(files); selected = {}; paint(); }
		catch (e) { hint.textContent = '录音读取失败：' + (e.message || '未知'); }
	}
	load();
	return ui.card('录音', [body, hint, E('p', { 'class': 'as-caption' }, '删除会同时删除本地/远端两个分轨。')]);
}

return view.extend({
	render: function() {
		var parts = sms.render(true);
		return ui.page('messages', '短信与录音。', '查看/发送短信，管理设备上的通话录音。', [parts.compose, parts.inbox, recordingsCard()]);
	},
	handleSaveApply: null, handleSave: null, handleReset: null
});
