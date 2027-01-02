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
// Join only on the exact recording path stored by the gateway. Repeated
// calls to the same number and files from before the history window coexist.
function mergeCalls(history, groups) {
	var remaining=new Map();
	groups.forEach(function(g){
		g.master=(g.dir?g.dir+'/':'')+g.stem+'.wav';
		remaining.set(g.master,g);
	});
	var entries=history.map(function(r){
		var recordings=[];
		(r.recordings||[]).forEach(function(name){
			if(remaining.has(name)){
				recordings.push(remaining.get(name));
				remaining.delete(name);
			}
		});
		return {call:r,number:r.number,time:Date.parse(r.started_at)/1000||0,
			direction:r.direction==='incoming'?'呼入':'呼出',recordings:recordings};
	});
	remaining.forEach(function(g){
		var number=(/-(?:in|out)-(\+?\d+)/.exec(g.stem)||[])[1];
		entries.push({number:number,time:g.time||0,recordings:[g],
			direction:/-in(?:-|$)/.test(g.stem)?'呼入':/-out(?:-|$)/.test(g.stem)?'呼出':'通话'});
	});
	return entries.sort(function(a,b){return b.time-a.time;});
}

function historyCard() {
	var data=null,meta={},groups=[],entries=[],selected=new Set();
	var query='',mode='',page=1,per=8,busy=false,manage=false;
	var search=E('input',{type:'search','class':'as-input',placeholder:'搜索号码、日期、呼入或呼出','aria-label':'搜索通话记录和录音'});
	var body=E('div',{'class':'as-log-list'});
	var hint=E('p',{'class':'as-caption','aria-live':'polite'});
	var space=E('div',{'class':'as-caption'}),policy=E('div',{'class':'as-caption'});
	var card=ui.card('通话记录与录音',[search,body,E('div',{'class':'as-record-stats'},[space,policy,hint])]);
	card.classList.add('as-log-card','as-unified-log');
	search.addEventListener('input',function(){
		query=search.value.trim().toLowerCase();page=1;selected.clear();paint();
	});
	function urlFor(n){
		var base=window.location.protocol==='https:'?(meta.base_web||'/airsim-recordings'):(meta.base||'http://'+window.location.hostname+':8790');
		return base+'/'+n.split('/').map(encodeURIComponent).join('/')+'?t='+encodeURIComponent(meta.token||'');
	}
	function redial(r){
		try{
			window.sessionStorage.setItem('airsim-redial',JSON.stringify({id:r.id,time:Date.now()}));
			window.location.assign(L.url('admin','services','airsim','overview')+'#as-overview-phone');
		}catch(e){hint.textContent='无法打开拨号卡片，请在概览手动输入号码。';}
	}
	function button(label,click,disabled,kind){
		return E('button',{type:'button','class':'as-button '+(kind||'as-secondary'),disabled:disabled||busy?'disabled':null,click:click},label);
	}
	function filter(key,label){
		var active=mode===key;
		var b=button(active?'显示全部':label,function(){
			mode=active?'':key;page=1;selected.clear();paint();
		},false,active?'as-primary':'as-secondary');
		b.setAttribute('aria-pressed',String(active));
		return b;
	}
	function matches(e){
		var r=e.call;
		if(mode==='recorded'&&!e.recordings.length)return false;
		if(mode==='missed'&&!(r&&r.missed))return false;
		if(mode==='abnormal'&&!(r&&(endIssue(r)||qualityText(r.quality))))return false;
		return !query||[e.number,e.direction,fmtTime(e.time),r&&r.started_at].join(' ').toLowerCase().includes(query)||
			e.recordings.some(function(g){return (g.master+' '+fmtTime(g.time)).toLowerCase().includes(query);});
	}
	function pause(el){el.querySelectorAll('audio').forEach(function(a){a.pause();});}
	function recording(g,index,count){
		var details=E('details',{'class':'as-call-player'},[
			E('summary',{},count>1?'查看录音 · 第 '+(index+1)+' 段':'查看录音')
		]);
		details.addEventListener('toggle',function(){
			if(!details.open){pause(details);return;}
			if(details.querySelector('audio'))return;
			details.appendChild(E('div',{'class':'as-caption'},fmtDur(Math.round(g.seconds))+' · '+fmtSize(g.size)+' · '+g.tracks.length+' 条音轨'));
			details.appendChild(trackPlayer(g.tracks,urlFor));
			details.appendChild(button('删除此段录音',function(){return remove([g.master],false);},meta.busy||!meta.revision,'as-secondary as-log-danger'));
		});
		return details;
	}
	function paint(){
		pause(body);
		var matched=entries.filter(matches),pages=Math.max(1,Math.ceil(matched.length/per));
		page=Math.min(page,pages);
		var rows=matched.slice((page-1)*per,page*per),boxes=[];
		var blocked=busy||meta.busy||!meta.revision;
		var tools=E('div',{'class':'as-buttons as-log-tools'},[
			button('刷新记录',function(){return load();}),filter('missed','只看未接'),
			filter('abnormal','只看异常'),filter('recorded','只看录音'),
			button(manage?'完成管理':'管理',function(){manage=!manage;selected.clear();paint();})
		]);
		body.replaceChildren(tools);
		var selectPage=button('全选本页',function(){
			var next=!boxes.every(function(item){return item.box.checked;});
			boxes.forEach(function(item){item.box.checked=next;pick(item.name,next);});
			updateSelection();
		});
		var del=button('删除选中录音',function(){return remove(Array.from(selected),false);},true,'as-secondary as-log-danger');
		function pick(name,checked){if(checked)selected.add(name);else selected.delete(name);}
		function updateSelection(){
			selectPage.disabled=!!(blocked||!boxes.length);
			selectPage.textContent=boxes.length&&boxes.every(function(x){return x.box.checked;})?'取消全选':'全选本页';
			del.textContent='删除选中录音'+(selected.size?'（'+selected.size+'）':'');
			del.disabled=!!(blocked||!selected.size);
		}
		var actions=E('div',{'class':'as-buttons as-log-tools as-log-manage'},[
			selectPage,del,
			button('清空通话记录',clear,!!query||!!mode||!data||!data.revision||!data.rows.length,'as-secondary as-log-danger'),
			button('清空全部录音',function(){return remove(groups.map(function(g){return g.master;}),true);},
				blocked||!groups.length||!!query||!!mode,'as-secondary as-log-danger')
		]);
		actions.hidden=!manage;body.appendChild(actions);
		if(busy){body.appendChild(E('p',{'class':'as-caption'},'正在更新…'));return;}
		var compare=data&&compareCalls(data);
		if(compare)body.appendChild(compare);
		if(data&&data.unsaved)body.appendChild(E('p',{'class':'as-caption'},'本机记录存储异常，列表可能不完整。请检查设备存储。'));
		if(!rows.length)body.appendChild(E('p',{'class':'as-caption'},query||mode?'没有匹配的记录。':'暂无通话记录或录音。'));
		rows.forEach(function(e){
			var r=e.call;
			var state=!r?(data?'仅录音':'录音'):r.missed?'未接':r.connected?fmtDur(r.duration_sec):'未接通';
			var head=E('div',{'class':'as-entry-head'},[
				E('div',{'class':'as-entry-info'},[
					entryLabel(e.number,e.direction,state,r&&r.missed),
					E('span',{'class':'as-caption'},fmtTime(e.time)+(!r?' · '+fmtDur(Math.round(e.recordings[0].seconds)):''))
				])
			]);
			var row=E('article',{'class':'as-log-row as-call-entry'},[head]);
			if(r&&r.id&&/^\+?[0-9]{3,20}$/.test(r.number||''))head.appendChild(button('回拨填号',function(){redial(r);}));
			e.recordings.forEach(function(g,i){
				if(manage){
					var box=E('input',{type:'checkbox',checked:selected.has(g.master)?'checked':null,disabled:blocked?'disabled':null,
						change:function(){pick(g.master,box.checked);updateSelection();}});
					boxes.push({box:box,name:g.master});
					row.appendChild(E('label',{'class':'as-pick-record'},[box,'选择录音'+(e.recordings.length>1?' '+(i+1):'')]));
				}
				row.appendChild(recording(g,i,e.recordings.length));
			});
			if(r&&endIssue(r))row.appendChild(E('span',{'class':'as-caption'},endIssue(r)));
			if(r&&r.quality)row.appendChild(qualityPanel(r.quality));
			body.appendChild(row);
		});
		updateSelection();
		if(pages>1)body.appendChild(E('div',{'class':'as-buttons as-log-pages'},[
			button('上一页',function(){page--;paint();},page<=1),E('span',{},page+' / '+pages),
			button('下一页',function(){page++;paint();},page>=pages)]));
	}
	async function load(notice){
		if(busy)return;
		busy=true;selected.clear();paint();
		try{
			var results=await Promise.all([listHistory().catch(function(){return null;}),listRec().catch(function(){return null;})]);
			var h=results[0],r=results[1],errors=[];
			data=h&&h.ok&&Array.isArray(h.rows)?h:null;
			meta=r&&r.ok&&Array.isArray(r.files)?r:{};
			if(!data)errors.push('通话记录读取失败，请刷新重试。');
			if(!meta.files)errors.push('录音读取失败，请刷新重试。');
			groups=groupCalls(meta.files||[]);
			entries=mergeCalls(data?data.rows:[],groups);
			space.textContent=[data?'通话 '+data.rows.length+' 条':'',meta.files?'录音 '+groups.length+' 段 · '+fmtSize(meta.total):'',
				meta.free>=0?'可用 '+fmtSize(meta.free):'',meta.minutes>=0?'预计还可录 '+Math.floor(meta.minutes/60)+' 小时 '+meta.minutes%60+' 分钟':''].filter(Boolean).join(' · ');
			policy.textContent=meta.busy?'通话或录音处理中，暂时不能删除录音。':meta.days?'新录音保留 '+meta.days+' 天，上限 '+fmtSize(meta.limit)+'。升级前录音受保护。':'';
			hint.textContent=errors.join('')+(notice||'');
		}finally{busy=false;paint();}
	}
	async function clear(){
		if(busy||mode||query||!data||!data.revision||!window.confirm('清空本机全部 '+data.rows.length+' 条通话记录和概览未接列表？录音和手机记录将保留。'))return;
		busy=true;paint();
		var note='清空结果未知，请核对列表。';
		try{
			var r=await clearHistory(data.revision);
			note=({cleared:'已清空本机通话记录。',stale:'记录已变化，未清空。请重新核对。',storage:'存储异常，请核对记录。'})[r.result]||note;
		}catch(e){}
		finally{busy=false;await load(note);}
	}
	async function remove(names,all){
		if(busy||meta.busy||!meta.revision||!names.length||(all&&(query||mode)))return;
		if(!window.confirm('删除'+(all?'全部':'所选')+' '+names.length+' 段录音及分轨？通话记录将保留。录音删除后不可恢复。'))return;
		var rev=meta.revision,n=0,message;
		busy=true;paint();
		try{
			for(var name of names){
				var r=all?await delAllRec(rev):await delRec(name,rev);
				if(!r||!r.ok||!r.revision)throw Error(r&&r.error||'结果未知，请核对列表。');
				rev=r.revision;n+=r.removed||1;
				if(all)break;
			}
			message='已删除 '+n+' 段录音。';
		}catch(e){message='已确认删除 '+n+' 段。'+e.message;}
		busy=false;await load(message);
	}
	load();
	return card;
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

function compareCalls(data) {
 var live=data.live_quality, latest=data.rows[0], prior=data.rows[1];
 if(!live&&!latest)return null;
 var left=live||(latest&&latest.quality), right=live?(latest&&latest.quality):(prior&&prior.quality);
 if(!left&&!right)return null;
 function metric(name,render) {
  function value(q){return q?render(q):'—';}
  return E('tr',{},[E('th',{scope:'row'},name),E('td',{},value(left)),E('td',{},value(right))]);
 }
 function pair(a,b){return function(q){return q.segments?(q[a]||0)+' / '+(q[b]||0):'—';};}
 function ms(q,key){return q.segments?(q[key]||0)+' ms':'—';}
 return E('details',{'class':'as-quality'},[
  E('summary',{},live?'通话诊断 · 当前与上一通':'通话诊断 · 最近两通'),
  E('table',{'aria-label':'通话质量对比','class':'as-compare'},[
   E('thead',{},[E('tr',{},['指标',live?'当前连接':'最近一通','上一通'].map(function(t){return E('th',{scope:'col'},t);}))]),
   E('tbody',{},[
    metric('上行 / 下行帧',pair('up','down')),
    metric('丢帧 / 补帧',pair('drops','fills')),
    metric('最长间隔',function(q){return ms(q,'gap_ms');}),
    metric('最长排队',function(q){return ms(q,'queue_ms');}),
    metric('上行近静音',function(q){return ms(q,'up_quiet_ms');}),
    metric('下行近静音',function(q){return ms(q,'down_quiet_ms');}),
    metric('等待音',function(q){return q.early_frames?(q.waiting_frames||0)*20+' ms':'—';}),
    metric('云端恢复提示',function(q){return q.recovery_hints!=null?String(q.recovery_hints):'—';}),
    metric('云端丢帧',function(q){return q.cloud_drops!=null?String(q.cloud_drops):'—';})
   ])
  ]),
  E('div',{'class':'as-caption'},'点「刷新记录」更新快照。当前仅统计本段连接，结束后合并各段。— 表示没有数据。')
 ]);
}

function endIssue(r){
 return ({resources:'运营商语音资源不足',busy:'对方忙线',no_answer:'对方未接听',congestion:'运营商网络拥塞'})[r.end_issue]||'';
}
function qualityText(q) {
	if(!q)return '';
 if(!q.segments&&q.early_frames)return q.waiting_frames?'接通前曾补等待音':'';
 var hints=[];
 if(q.cloud_drops||q.recovery_hints)hints.push('云端媒体波动');
 if(!q.segments)return hints.join(' · ');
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
	var text=qualityText(q), notes=[];
 if(q.early_frames)notes.push(E('div',{'class':'as-caption'},'接通前音频 '+(q.early_frames*0.02).toFixed(2)+' 秒 · 补等待音 '+(q.waiting_frames||0)*20+' ms'));
 if(q.cloud_drops||q.recovery_hints)notes.push(E('div',{'class':'as-caption'},'云端上行恢复提示 '+(q.recovery_hints||0)+' 次 · 云端队列丢弃 '+(q.cloud_drops||0)+' 帧'));
 if(!q.segments&&notes.length)return E('div',{'class':'as-quality'},notes);
	return E('details',{'class':'as-quality'},[
		E('summary',{},text||'通话质量报告'),
  E('div',{},notes),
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

return view.extend({
	render: function() {
		var parts = sms.render(true), history=historyCard();
		return ui.page('messages', '短信与录音', '收发短信，查看通话记录和录音。', [parts.compose, parts.inbox, history]);
	},
	handleSaveApply: null, handleSave: null, handleReset: null
});
