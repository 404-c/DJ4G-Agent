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

var TABLE_CSS = '.as-root[data-page="messages"] table.as-table th{text-align:center!important}' + '.as-root[data-page="messages"] table.as-table .as-button{white-space:nowrap!important;padding-left:10px!important;padding-right:10px!important}' + '.as-root[data-page="messages"] table.as-table{table-layout:fixed!important;width:auto!important}\n.as-root[data-page="messages"] table.as-table th,.as-root[data-page="messages"] table.as-table td{padding:10px 5px!important;white-space:nowrap;text-align:left!important}\n.as-root[data-page="messages"] table.as-table th:nth-child(1),.as-root[data-page="messages"] table.as-table td:nth-child(1){width:32px!important}\n.as-root[data-page="messages"] table.as-table th:nth-child(2),.as-root[data-page="messages"] table.as-table td:nth-child(2){width:146px!important}\n.as-root[data-page="messages"] table.as-table th:nth-child(3),.as-root[data-page="messages"] table.as-table td:nth-child(3){width:52px!important}\n.as-root[data-page="messages"] table.as-table th:nth-child(4),.as-root[data-page="messages"] table.as-table td:nth-child(4){width:104px!important}\n.as-root[data-page="messages"] table.as-table th:nth-child(5),.as-root[data-page="messages"] table.as-table td:nth-child(5){width:66px!important}\n.as-root[data-page="messages"] table.as-table th:nth-child(6),.as-root[data-page="messages"] table.as-table td:nth-child(6){width:300px!important}\n.as-root[data-page="messages"] table.as-table td:nth-child(6) audio{min-width:250px!important;height:30px}\n.as-root[data-page="messages"] table.as-table th:nth-child(7),.as-root[data-page="messages"] table.as-table td:nth-child(7),\n.as-root[data-page="messages"] table.as-table th:nth-child(8),.as-root[data-page="messages"] table.as-table td:nth-child(8){width:60px!important;text-align:center!important;display:table-cell!important}\n';

var listHistory = rpc.declare({ object:'airsim', method:'call_history', expect:{}, reject:true, nobatch:true });
var clearHistory = rpc.declare({ object:'airsim', method:'call_history_clear', params:['revision'], expect:{}, reject:true, nobatch:true });

function historyCard() {
	var body=E('div'), hint=E('p',{'class':'as-caption','aria-live':'polite'}), page=1, per=8;
	var data=null, busy=false, missed=false, masters=new Set(), urlFor, reloadFiles;
	function button(label, click, disabled) {
		return E('button',{type:'button','class':'as-button as-secondary',disabled:disabled?'disabled':null,click:click},label);
	}
	function paint() {
		var all=data?data.rows:[], rows=missed?all.filter(function(r){return r.missed;}):all;
		var pages=Math.max(1,Math.ceil(rows.length/per));
		page=Math.min(page,pages);
		body.replaceChildren(E('div',{'class':'as-buttons'},[
			button('刷新记录',function(){load(true);},busy),
			button(missed?'显示全部':'只看未接',function(){missed=!missed;page=1;paint();},busy),
			button('清空通话记录',clear,busy||!all.length||!data.revision)
		]));
		if(!data)return;
		if(data.unsaved)body.appendChild(E('p',{'class':'as-caption'},'本机记录存储异常，列表可能不完整。请检查设备存储。'));
		if(!rows.length)body.appendChild(E('p',{'class':'as-caption'},missed?'暂无未接来电。':'暂无通话记录。'));
		rows.slice((page-1)*per,page*per).forEach(function(r){
			var dir=r.direction==='incoming'?'呼入':'呼出';
			var state=r.missed?'未接':r.connected?fmtDur(r.duration_sec):'未接通';
			var row=E('div',{style:'border-top:1px solid var(--as-border, #8884);padding:10px 0;overflow-wrap:anywhere'},[
				E('strong',{},(r.number||'未知号码')+' · '+dir+' · '+state),
				E('div',{'class':'as-caption'},fmtTime(Date.parse(r.started_at)/1000))]);
			var links=(r.recordings||[]).filter(function(n){return masters.has(n);});
			if(links.length) {
				var player=E('details',{},[E('summary',{},'查看录音'+(links.length>1?' · '+links.length+' 段':''))]);
				player.addEventListener('toggle',function(){
					if(!player.open){player.querySelectorAll('audio').forEach(function(el){el.pause();});return;}
					if(player.querySelector('audio'))return;
					links.forEach(function(n){player.appendChild(E('audio',{controls:'controls',preload:'none',style:'max-width:100%',src:urlFor(n)}));});
				});
				row.appendChild(player);
			}
			body.appendChild(row);
		});
		if(pages>1)body.appendChild(E('div',{'class':'as-buttons'},[
			button('上一页',function(){page--;paint();},page<=1||busy),E('span',{},page+' / '+pages),
			button('下一页',function(){page++;paint();},page>=pages||busy)]));
	}
	async function load(refresh,notice) {
		if(busy)return;
		busy=true;paint();
		try{
			if(refresh&&reloadFiles)await reloadFiles();
			var r=await listHistory();
			if(!r.ok||!Array.isArray(r.rows))throw Error();
			data=r;hint.textContent=notice||'仅保留本机最近 200 条，清空不影响录音和手机记录。';
		}catch(e){data=null;hint.textContent='通话记录读取失败，请刷新重试。';}
		finally{busy=false;paint();}
	}
	async function clear() {
		if(busy||!data||!data.revision||!window.confirm('清空本机全部 '+data.rows.length+' 条通话记录和概览未接列表？录音和手机记录将保留。'))return;
		busy=true;paint();
		var note='清空结果未知，请核对列表。';
		try {
			var r=await clearHistory(data.revision);
			note=({cleared:'已清空本机通话记录。',stale:'记录已变化，未清空。请重新核对。',storage:'存储异常，请核对记录。'})[r.result]||note;
		}catch(e){}
		finally{busy=false;await load(false,note);}
	}
	load(false);
	return {card:ui.card('通话记录',[body,hint]), update:function(files,url,reload){
		masters=new Set(files.map(function(f){return f.name;}));urlFor=url;reloadFiles=reload;paint();
	}};
}

function recordingsCard(history) {
	var files = [], calls = [], selected = {}, body = E('div'), hint = E('p', { 'class': 'as-caption' }, ''), filter = '';
	var base = '', webBase = '', token = '', page = 1, PER = 20;
	function recBase() { return (window.location.protocol === 'https:' && (webBase || '/airsim-recordings')) || base; }
	function urlFor(n) { return recBase() + '/' + n.split('/').map(encodeURIComponent).join('/') + '?t=' + encodeURIComponent(token); }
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
				E('td', { style: 'white-space:nowrap' }, [E('span', { 'class': 'as-dir-tag' }, dirTag(c.stem))]),
				E('td', { style: 'white-space:nowrap;text-align:left' }, numberTag(c.stem)),
				E('td', { style: 'white-space:nowrap' }, fmtSize(c.size)),
				E('td', {}, [
					(function () {
						var tracks = [['合并', '.wav'], ['本机', '-local.wav'], ['远端', '-remote.wav']];
						var idx = 0;
						var btn = E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px;white-space:nowrap' }, '音轨：合并');
						var audio = E('audio', { controls: 'controls', preload: 'none', src: urlFor(merged), style: 'height:34px;width:auto;flex:1 1 auto;min-width:200px' });
						btn.addEventListener('click', function () {
							idx = (idx + 1) % tracks.length;
							btn.textContent = '音轨：' + tracks[idx][0];
							audio.src = urlFor((c.dir ? c.dir + '/' : '') + c.stem + tracks[idx][1]);
							audio.load();
						});
						var speeds = [1, 1.5, 2, 0.5], si = 0;
						var spd = E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 8px;white-space:nowrap' }, '1x');
						spd.addEventListener('click', function () {
							si = (si + 1) % speeds.length;
							audio.playbackRate = speeds[si];
							spd.textContent = speeds[si] + 'x';
						});
						return E('div', { style: 'display:flex;align-items:center;gap:6px' }, [btn, spd, audio]);
					})()
				]),
				E('td', { style: 'white-space:nowrap' }, [E('a', { 'class': 'as-button as-secondary', style: 'padding:4px 12px', href: urlFor(merged), download: c.stem + '.wav' }, '下载')]),
				E('td', { style: 'white-space:nowrap' }, [E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px', click: async function () {
					if (!window.confirm('删除 ' + c.stem + '（含本地/远端）？')) return;
					try { await delRec(merged); load(); } catch (e) { window.alert('删除失败：' + (e.message || '错误')); }
				} }, '删除')])
			]);
		});
		body.appendChild(E('p', { 'class': 'as-caption as-scroll-hint' }, '左右滑动表格可查看大小、试听、下载和删除。'));
		body.appendChild(E('div', { 'class': 'as-table-scroll' }, [E('table', { 'class': 'as-table', style: 'width:100%' }, [
			E('thead', {}, [E('tr', {}, [E('th', {}, ''), E('th', {}, '时间'), E('th', {}, '方向'), E('th', {}, '号码'), E('th', {}, '大小'), E('th', {}, '试听'), E('th', {}, '下载'), E('th', {}, '删除')])]),
			E('tbody', {}, rows)
		])]));
		var tb = body.querySelector('table.as-table');
		if (tb) {
			tb.style.setProperty('table-layout', 'fixed', 'important');
			tb.style.setProperty('width', '100%', 'important');
			tb.style.setProperty('align-self', 'flex-start', 'important');
			tb.style.setProperty('display', 'table', 'important');
			var Wd = [34, 162, 64, 124, 70, 360, 84, 84];
			Array.prototype.forEach.call(tb.querySelectorAll('th, td'), function (c, i) {
				var j = i % Wd.length;
				c.style.setProperty('width', (Wd[j] / 1112 * 100).toFixed(2) + '%', 'important');
				c.style.setProperty('padding', '10px 9px', 'important');
				c.style.setProperty('white-space', 'nowrap', 'important');
				if (c.tagName === 'TH') c.style.setProperty('text-align', 'center', 'important');
				if (c.tagName === 'TD' && j === 3) {
					c.style.setProperty('text-align', 'left', 'important');
				} else if (c.tagName === 'TD' && j >= 1 && j <= 5) {
					c.style.setProperty('text-align', 'center', 'important');
					if (j === 5 && c.firstElementChild) c.firstElementChild.style.setProperty('justify-content', 'center', 'important');
				}
				if (j === 2) c.style.setProperty('text-align', 'center', 'important');
			});
		}
		body.appendChild(E('div', { 'class': 'as-buttons', style: 'align-items:center' }, [
			E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px', disabled: page <= 1 ? 'disabled' : null, click: function () { page--; paint(); } }, '上一页'),
			E('span', { 'class': 'as-caption', style: 'margin:0 10px' }, '第 ' + page + ' / ' + pages + ' 页'),
			E('button', { type: 'button', 'class': 'as-button as-secondary', style: 'padding:4px 12px', disabled: page >= pages ? 'disabled' : null, click: function () { page++; paint(); } }, '下一页')
		]));
	}
	async function load() {
		try { var r = await listRec(); files = (r && r.files) || []; base = (r && r.base) || ''; webBase = (r && (r.base_web || r.web_base)) || '/airsim-recordings'; token = (r && r.token) || ''; calls = groupCalls(files); selected = {}; history.update(files,urlFor,load); paint(); }
		catch (e) { history.update([],urlFor,load); hint.textContent = '录音读取失败：' + (e.message || '未知'); }
	}
	load();
	return ui.card('录音', [E('style', {}, TABLE_CSS), E('style', {}, '.as-root[data-page="messages"] table.as-table thead th{text-align:center!important}'), body, hint, E('p', { 'class': 'as-caption' }, '删除会同时删除本地/远端两个分轨。')]);
}

return view.extend({
	render: function() {
		var parts = sms.render(true), history=historyCard();
		return ui.page('messages', '短信与录音。', '查看/发送短信，管理本机通话记录和录音。', [parts.compose, parts.inbox, history.card, recordingsCard(history)]);
	},
	handleSaveApply: null, handleSave: null, handleReset: null
});
