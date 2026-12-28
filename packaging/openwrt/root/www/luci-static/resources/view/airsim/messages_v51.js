'use strict';
'require view';
'require view.airsim.ui as ui';
'require rpc';
'require view.airsim.sms as sms';

var listRec = rpc.declare({ object: 'airsim', method: 'recordings_list', expect: {}, reject: true, nobatch: true });
var delRec = rpc.declare({ object: 'airsim', method: 'recordings_delete', params: ['name','revision'], expect: {}, reject: true, nobatch: true });
var delAllRec = rpc.declare({ object: 'airsim', method: 'recordings_delete_all', params:['revision'], expect: {}, reject: true, nobatch: true });

function fmtSize(n) { n = Number(n) || 0; if(n>=1073741824)return (n/1073741824).toFixed(1)+' GB'; return n > 1048576 ? (n / 1048576).toFixed(1) + ' MB' : (n > 1024 ? Math.round(n / 1024) + ' KB' : n + ' B'); }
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
		if (!g) { g = map[key] = { key: key, dir: dir, stem: stem, time: f.mtime, size: 0, tracks: [], merged: '', count: 0 }; }
		g.size += Number(f.size) || 0; g.count++;
  var stereo=/^cloud-call-/.test(base)&&!/-(local|remote)\.wav$/.test(base);
  g.seconds=Math.max(g.seconds||0,Math.max(0,(Number(f.size)||0)-44)/(stereo?32000:16000));
		if (f.mtime > g.time) g.time = f.mtime;
		if (!/-(local|remote)\.wav$/.test(base)) {g.merged=f.name;g.tracks.unshift(f.name);} else g.tracks.push(f.name);
	});
	return Object.keys(map).map(function (k) { return map[k]; }).sort(function (a, b) { return b.time - a.time; });
}

var listHistory = rpc.declare({ object:'airsim', method:'call_history', expect:{}, reject:true, nobatch:true });
var clearHistory = rpc.declare({ object:'airsim', method:'call_history_clear', params:['revision'], expect:{}, reject:true, nobatch:true });

function entryLabel(number, direction, state, missed) {
	return E('span',{'class':'as-entry-label'},[
		E('strong',{},number||'未知号码'),
		E('span',{'class':'as-entry-direction'},[E('span',{'class':'as-separator'},' · '),direction]),
		E('span',{'class':missed?'as-entry-missed':'as-entry-duration'},' · '+state)
	]);
}
function logCard(title, search, list, footer) {
	var card=ui.card(title,[search,list,footer]);
	card.classList.add('as-log-card');
	return card;
}

function historyCard() {
 var query='',abnormal=false;
 var search=E('input',{type:'search','class':'as-input',placeholder:'搜索号码、日期、呼入或呼出','aria-label':'搜索通话记录',style:'width:100%;box-sizing:border-box'});
 search.addEventListener('input',function(){query=search.value.trim().toLowerCase();page=1;paint();});
 function redial(r){
   try{
    window.sessionStorage.setItem('airsim-redial', JSON.stringify({id:r.id,time:Date.now()}));
    window.location.assign(L.url('admin','services','airsim','overview')+'#as-overview-phone');
   }catch(e){hint.textContent='无法打开拨号卡片，请在概览手动输入号码。';}
 }

	var body=E('div',{'class':'as-log-list'}), hint=E('p',{'class':'as-caption','aria-live':'polite'}), page=1, per=8;
	var data=null, busy=false, missed=false, masters=new Set(), urlFor, reloadFiles;
	function button(label, click, disabled) {
		return E('button',{type:'button','class':'as-button as-secondary',disabled:disabled?'disabled':null,click:click},label);
	}
	function paint() {
		var all=data?data.rows:[], rows=all.filter(function(r){
   var text=(r.number||'')+' '+(r.started_at||'')+' '+fmtTime(Date.parse(r.started_at)/1000)+' '+(r.direction==='incoming'?'呼入':'呼出');
   return (!missed||r.missed)&&(!abnormal||qualityText(r.quality))&&text.toLowerCase().includes(query);
  });
  body.querySelectorAll('audio').forEach(function(el){el.pause();});
		var pages=Math.max(1,Math.ceil(rows.length/per));
		page=Math.min(page,pages);
		body.replaceChildren(E('div',{'class':'as-buttons as-log-tools'},[
			button('刷新记录',function(){load(true);},busy),
			button(missed?'显示全部':'只看未接',function(){missed=!missed;page=1;paint();},busy),
			button(abnormal?'取消异常筛选':'只看异常',function(){abnormal=!abnormal;page=1;paint();},busy),
   button('清空通话记录',clear,busy||!all.length||!data.revision||!!query||abnormal||missed)
		]));
		if(!data)return;
		if(data.unsaved)body.appendChild(E('p',{'class':'as-caption'},'本机记录存储异常，列表可能不完整。请检查设备存储。'));
		if(!rows.length)body.appendChild(E('p',{'class':'as-caption'},query||abnormal?'没有匹配的通话。':missed?'暂无未接来电。':'暂无通话记录。'));
		rows.slice((page-1)*per,page*per).forEach(function(r){
			var dir=r.direction==='incoming'?'呼入':'呼出';
			var state=r.missed?'未接':r.connected?fmtDur(r.duration_sec):'未接通';
			var head=E('div',{'class':'as-entry-head'},[
				E('div',{'class':'as-entry-info'},[
					entryLabel(r.number,dir,state,r.missed),
					E('span',{'class':'as-caption'},fmtTime(Date.parse(r.started_at)/1000))
				])
			]);
			var row=E('article',{'class':'as-log-row as-call-entry'},[head]);
			if(r.id&&/^\+?[0-9]{3,20}$/.test(r.number||''))head.appendChild(button('回拨填号',function(){redial(r);},busy));
   if(r.quality)row.appendChild(qualityPanel(r.quality));
   var links=(r.recordings||[]).filter(function(n){return masters.has(n);});
			if(links.length) {
				var player=E('details',{'class':'as-call-player'},[E('summary',{},'查看录音'+(links.length>1?' · '+links.length+' 段':''))]);
				player.addEventListener('toggle',function(){
					if(!player.open){player.querySelectorAll('audio').forEach(function(el){el.pause();});return;}
					if(player.querySelector('audio'))return;
					links.forEach(function(n){var stem=n.slice(0,-4);player.appendChild(trackPlayer([n,stem+'-local.wav',stem+'-remote.wav'].filter(function(f){return masters.has(f);}),urlFor));});
				});
				row.appendChild(player);
			}
			body.appendChild(row);
		});
		if(pages>1)body.appendChild(E('div',{'class':'as-buttons as-log-pages'},[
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
		if(busy||missed||abnormal||query||!data||!data.revision||!window.confirm('清空本机全部 '+data.rows.length+' 条通话记录和概览未接列表？录音和手机记录将保留。'))return;
		busy=true;paint();
		var note='清空结果未知，请核对列表。';
		try {
			var r=await clearHistory(data.revision);
			note=({cleared:'已清空本机通话记录。',stale:'记录已变化，未清空。请重新核对。',storage:'存储异常，请核对记录。'})[r.result]||note;
		}catch(e){}
		finally{busy=false;await load(false,note);}
	}
	load(false);
	return {card:logCard('通话记录',search,body,hint), update:function(files,url,reload){
		masters=new Set(files.map(function(f){return f.name;}));urlFor=url;reloadFiles=reload;paint();
	}};
}

function trackPlayer(names, urlFor) {
	var first=names[0];
	var audio=E('audio',{controls:'controls',preload:'none',style:'display:block;width:100%;min-width:0;height:36px',src:urlFor(first)});
	var download=E('a',{'class':'as-button as-secondary',href:urlFor(first),download:first.split('/').pop()},'下载');
	var speed=E('button',{type:'button','class':'as-button as-secondary'},'1×');
	var rates=[1,1.25,1.5,2,.75],index=0;
	speed.addEventListener('click',function(){index=(index+1)%rates.length;audio.playbackRate=rates[index];speed.textContent=rates[index]+'×';});
	var controls=E('div',{'class':'as-buttons',style:'flex-wrap:wrap;gap:6px'});
	var buttons=[];
	names.forEach(function(n){
		var title=/-local\.wav$/.test(n)?'我方':/-remote\.wav$/.test(n)?'对方':'双方';
		var b=E('button',{type:'button','class':'as-button '+(n===first?'as-primary':'as-secondary'),'aria-pressed':String(n===first)},title);
		b.addEventListener('click',function(){
			if(b.getAttribute('aria-pressed')==='true')return;
			var pos=audio.currentTime,playing=!audio.paused;
			audio.pause();
			buttons.forEach(function(el){el.className='as-button '+(el===b?'as-primary':'as-secondary');el.setAttribute('aria-pressed',String(el===b));});
			audio.onloadedmetadata=function(){
				audio.currentTime=Math.min(pos||0,audio.duration||0);
				audio.playbackRate=rates[index];
				if(playing)audio.play().catch(function(){});
			};
			audio.preload='metadata';audio.src=download.href=urlFor(n);download.download=n.split('/').pop();audio.load();
		});
		buttons.push(b);controls.appendChild(b);
	});
	controls.appendChild(speed);controls.appendChild(download);
	return E('div',{'class':'as-track-player'},[controls,audio]);
}

function qualityText(q) {
	if(!q)return '';
	var hints=[];
	if(q.write_errors)hints.push('声卡写入异常');
	if(!q.up||q.up_quiet_ms>=4000)hints.push('检查上行或手动静音');
	if(!q.down||q.down_quiet_ms>=4000)hints.push('检查下行或对端静音');
	if(q.up_rails||q.sent_rails)hints.push('传输信号触顶');
	if(q.raw_rails)hints.push('模块输入触顶');
	if(q.drops||q.fills>=5)hints.push('有丢帧或补帧');
	else if(q.down_gaps||q.gap_ms>=250)hints.push('音频帧间隔较长');
	return hints.join(' · ');
}
function qualityPanel(q) {
	var text=qualityText(q);
	return E('details',{'class':'as-quality'},[
		E('summary',{},text||'通话质量报告'),
		E('div',{'class':'as-caption'},[
			E('div',{},'音频连接 '+q.segments+' 段 · 本机最高排队估算 '+q.queue_ms+' ms · 最长帧间隔 '+q.gap_ms+' ms'),
			E('div',{},'上行 / 下行长间隔 '+q.up_gaps+' / '+q.down_gaps+' 次 · 丢帧 '+q.drops+' · 补帧 '+q.fills+(q.reserve?' · 静音预留 '+q.reserve+' 帧':'')),
			(q.matched_quiet||q.nonquiet_drops||q.aec_fallbacks)?E('div',{},'上行 · 已补过的迟到静音 '+(q.matched_quiet||0)+' 帧 · 非静音丢帧 '+(q.nonquiet_drops||0)+' 帧 · 回声保护 '+(q.aec_fallbacks||0)+' 帧'):'',
			E('div',{},'最长近静音 · 上行 '+q.up_quiet_ms+' ms · 下行 '+q.down_quiet_ms+' ms · 写入异常 '+q.write_errors+' 次'),
			E('div',{},'满幅采样 · 模块输入 '+q.raw_rails+' · 发往客户端 '+q.sent_rails+' · 上行 '+q.up_rails+' · 已平滑尖峰 '+q.spikes+(q.rounded?' · 已修整削波采样 '+q.rounded:'')),
			E('div',{},'长间隔按至少 80 ms 统计。手机可能成组发送音频，间隔长不一定会卡顿。排队时间只含网关缓冲。')
		])
	]);
}

function recordingsCard(history) {
	var files=[],calls=[],selected={},filter='',page=1,per=8,meta={},busy=false;
	var body=E('div',{'class':'as-log-list'}),hint=E('p',{'class':'as-caption','aria-live':'polite'}),space=E('div',{'class':'as-caption'});
	var search=E('input',{type:'search','class':'as-input',placeholder:'搜索号码、日期、呼入或呼出','aria-label':'搜索录音',style:'width:100%;box-sizing:border-box'});
	search.addEventListener('input',function(){filter=search.value.trim().toLowerCase();selected={};page=1;paint();});
	function urlFor(n){
		var base=window.location.protocol==='https:'?(meta.base_web||'/airsim-recordings'):(meta.base||'http://'+window.location.hostname+':8790');
		return base+'/'+n.split('/').map(encodeURIComponent).join('/')+'?t='+encodeURIComponent(meta.token||'');
	}
	function button(label,fn,disabled){
		return E('button',{type:'button','class':'as-button as-secondary',click:fn,disabled:disabled||busy?'disabled':null},label);
	}
	function direction(c){return /-in(?:-|$)/.test(c.stem)?'呼入':/-out(?:-|$)/.test(c.stem)?'呼出':'通话';}
	function master(c){return (c.dir?c.dir+'/':'')+c.stem+'.wav';}
	async function remove(names,all){
		if(busy||meta.busy||!meta.revision||!names.length||!window.confirm('删除'+(all?'全部':'所选')+' '+names.length+' 通录音及分轨？不可恢复。'))return;
		var rev=meta.revision,n=0,message;
		busy=true;paint();
		try{
			for(var name of names){
				var r=all?await delAllRec(rev):await delRec(name,rev);
				if(!r||!r.ok||!r.revision)throw Error(r&&r.error||'结果未知，请核对列表。');
				rev=r.revision;n+=r.removed||1;
				if(all)break;
			}
			message='已删除 '+n+' 通录音。';
		}catch(e){message='已确认删除 '+n+' 通。'+e.message;}
		busy=false;await load();hint.textContent=message;
	}
	function paint(){
		body.querySelectorAll('audio').forEach(function(a){a.pause();});
		var matched=calls.filter(function(c){return (c.stem+' '+fmtTime(c.time)+' '+direction(c)).toLowerCase().includes(filter);});
		var pages=Math.max(1,Math.ceil(matched.length/per));page=Math.min(page,pages);
		var rows=matched.slice((page-1)*per,page*per),blocked=meta.busy||!meta.revision;
		function chosen(){return calls.filter(function(c){return selected[c.key];}).map(master);}
		var selectPage=button('全选本页',function(){
			var next=!rows.every(function(c){return selected[c.key];});
			rows.forEach(function(c,i){selected[c.key]=next;boxes[i].checked=next;});
			updateSelection();
		},!rows.length);
		var removeSelected=button('删除选中',function(){return remove(chosen(),false);},true);
		var boxes=[];
		function updateSelection(){
			var n=chosen().length;
			selectPage.textContent=rows.length&&rows.every(function(c){return selected[c.key];})?'取消全选':'全选本页';
			removeSelected.textContent='删除选中'+(n?'（'+n+'）':'');
			removeSelected.disabled=!!(busy||blocked||!n);
		}
		body.replaceChildren(E('div',{'class':'as-buttons as-log-tools'},[
			button('刷新',load),selectPage,removeSelected,
			button('清空全部',function(){return remove(calls.map(master),true);},blocked||!calls.length||!!filter)
		]));
		updateSelection();
		if(!rows.length)body.appendChild(E('p',{'class':'as-caption'},filter?'没有匹配的录音。':'暂无录音。'));
		rows.forEach(function(c){
			var n=(/-(?:in|out)-(\d+)/.exec(c.stem)||[])[1]||'未知号码';
			var box=E('input',{type:'checkbox',checked:selected[c.key]?'checked':null,disabled:busy?'disabled':null,
				'aria-label':'选择 '+n+' '+fmtTime(c.time),change:function(){selected[c.key]=box.checked;updateSelection();}});
			boxes.push(box);
			var details=E('details',{'class':'as-record-details'},[E('summary',{},[
				entryLabel(n,direction(c),fmtDur(Math.round(c.seconds))),
				E('span',{'class':'as-caption'},fmtTime(c.time)+' · '+fmtSize(c.size)+' · '+c.tracks.length+' 条音轨'),
				E('span',{'class':'as-track-toggle'},'播放与下载')
			])]);
			details.addEventListener('toggle',function(){
				if(!details.open){details.querySelectorAll('audio').forEach(function(a){a.pause();});return;}
				if(!details.querySelector('audio'))details.appendChild(trackPlayer(c.tracks,urlFor));
			});
			var del=button('删除',function(){return remove([master(c)],false);},blocked);
			del.setAttribute('aria-label','删除 '+n+' '+fmtTime(c.time)+' 的录音');
			body.appendChild(E('article',{'class':'as-log-row as-record-entry'},[box,details,del]));
		});
		if(pages>1)body.appendChild(E('div',{'class':'as-buttons as-log-pages'},[
			button('上一页',function(){page--;paint();},page===1),E('span',{},page+' / '+pages),button('下一页',function(){page++;paint();},page===pages)
		]));
	}
	async function load(){
		if(busy)return;
		busy=true;
		try{
			var r=await listRec();
			if(!r||!r.ok||!Array.isArray(r.files))throw Error(r&&r.error||'服务不可用');
			meta=r;files=r.files;calls=groupCalls(files);selected={};
			space.textContent='共 '+calls.length+' 通 · 录音 '+fmtSize(r.total)+(r.free>=0?' · 可用 '+fmtSize(r.free):'')+
				(r.minutes>=0?' · 预计还可录 '+Math.floor(r.minutes/60)+' 小时 '+r.minutes%60+' 分钟':'');
			hint.textContent=r.busy?'通话或录音处理中，暂时不能删除。':r.days?'新录音保留 '+r.days+' 天，上限 '+fmtSize(r.limit)+'。升级前录音受保护。':'';
			history.update(files,urlFor,load);
		}catch(e){meta={};files=[];calls=[];space.textContent='';history.update([],urlFor,load);hint.textContent='录音读取失败，'+e.message;}
		finally{busy=false;paint();}
	}
	load();
	return logCard('录音',search,body,E('div',{'class':'as-record-stats'},[space,hint]));
}


return view.extend({
	render: function() {
		var parts = sms.render(true), history=historyCard();
		return ui.page('messages', '短信与录音', '收发短信，查看通话记录和录音。', [parts.compose, parts.inbox, history.card, recordingsCard(history)]);
	},
	handleSaveApply: null, handleSave: null, handleReset: null
});
