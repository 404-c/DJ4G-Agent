'use strict';
'require view';
'require rpc';
'require view.airsim.ui as ui';

var listRec = rpc.declare({ object: 'airsim', method: 'recordings_list', expect: {}, reject: true, nobatch: true });
var delRec = rpc.declare({ object: 'airsim', method: 'recordings_delete', params: ['name'], expect: {}, reject: true, nobatch: true });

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
	if (isNaN(d.getTime()) || !t) return '未知';
	function p(x) { return (x < 10 ? '0' : '') + x; }
	return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':' + p(d.getMinutes());
}
function downloadURL(name) {
	return L.url('cgi-bin/cgi-download') + '?session=' + encodeURIComponent(L.env.sessionid || '') +
		'&path=' + encodeURIComponent('/opt/airsim/recordings/' + name);
}

return view.extend({
	load: function() { return listRec().catch(function() { return { ok: false, files: [] }; }); },
	render: function(data) {
		var files = (data && data.files) || [];
		var body = E('div');
		function paint() {
			body.replaceChildren();
			if (!files.length) {
				body.appendChild(E('p', { 'class': 'as-caption' }, '暂无录音。'));
				return;
			}
			body.appendChild(E('table', { 'class': 'as-table' }, [
				E('thead', {}, [E('tr', {}, ['时间', '时长', '大小', '试听 / 下载 / 删除'].map(function(h) { return E('th', {}, h); }))]),
				E('tbody', {}, files.map(function(f) {
					var url = downloadURL(f.name);
					var del = E('button', { type: 'button', 'class': 'as-text-button', click: async function() {
						if (!window.confirm('删除录音 ' + f.name + '？\n删除后不可恢复。')) return;
						try {
							await delRec(f.name);
							files = files.filter(function(x) { return x.name !== f.name; });
							paint();
						} catch (e) { window.alert('删除失败：' + (e.message || '未知错误')); }
					} }, '删除');
					return E('tr', {}, [
						E('td', {}, fmtTime(f.mtime)),
						E('td', {}, fmtDur(f.duration_s)),
						E('td', {}, fmtSize(f.size)),
						E('td', {}, [
							E('audio', { controls: 'controls', preload: 'none', src: url, style: 'height:32px;max-width:240px;display:block;margin-bottom:6px' }),
							E('a', { 'class': 'as-text-button', href: url, download: f.name }, '下载'), del
						])
					]);
				}))
			]));
		}
		paint();
		return ui.page('recordings', '录音，一拨就存。', '通话录音保存在设备本地；可在线试听、下载或删除。', [
			ui.card('本机录音', [body, E('p', { 'class': 'as-caption' }, '共 ' + files.length + ' 个；试听与下载经 LuCI 登录会话鉴权，不会公开暴露。')])
		]);
	},
	handleSaveApply: null,
	handleSave: null,
	handleReset: null
});
