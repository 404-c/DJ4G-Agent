'use strict';
'require baseclass';
'require rpc';

var statusRPC = rpc.declare({ object:'airsim', method:'status', expect:{}, reject:true });
var control = rpc.declare({ object:'airsim', method:'call_action', params:['action','number','call_id','operation_id'], expect:{}, reject:true, nobatch:true });
function token() {
 return Array.from(crypto.getRandomValues(new Uint8Array(16))).map(function(n) { return n.toString(16).padStart(2,'0'); }).join('');
}
function canTalk(s) {
 var origins=Array.isArray(s.webphone_origins)?s.webphone_origins:[s.webphone_origin];
 return !!(origins.indexOf(window.location.origin)>=0 && window.location.protocol==='https:' &&
  window.isSecureContext && navigator.mediaDevices && navigator.mediaDevices.getUserMedia &&
  window.WebSocket && window.AudioWorkletNode && (window.AudioContext || window.webkitAudioContext));
}
function closeMedia(x) {
 if (!x || x.closed) return;
 x.closed=true;clearTimeout(x.muteWatch);clearTimeout(x.timer);clearTimeout(x.retry);clearTimeout(x.reconnectTimer);clearInterval(x.watch);
 if (x.ws) { x.ws.onclose=x.ws.onmessage=x.ws.onerror=null; x.ws.close(); }
 if (x.track) x.track.onended=x.track.onmute=x.track.onunmute=null;
 if (x.stream) x.stream.getTracks().forEach(function(t){t.stop();});
 if (x.source) x.source.disconnect();
 if (x.node) { x.node.port.onmessage=null; x.node.port.close(); x.node.disconnect(); }
 if (x.ctx) { x.ctx.onstatechange=null; x.ctx.close().catch(function(){}); }
}

// This is a controller for the existing 03 card. It never mounts a second view.
return baseclass.extend({
 bindControls:function(initial,nodes,buttons,refreshOverview) {
  var s=initial||{},active=null,busy=false,disposed=false,refreshing=false,fresh=Date.now(),uncertain=false;
  var wasLive=false,stale=false,otherBusy=false;
  var popup=null,dismissed='',opening=false,lastIncoming='',expiry;
  var card=nodes.dialCard,number=nodes.dialNumber,dial=buttons.dial,answer=buttons.answer,end=buttons.hangup;
  var group=answer.parentNode;
  card.classList.add('as-webphone');
  var peer=E('strong',{'class':'as-wp-inline-peer',dir:'auto',hidden:true});
  card.insertBefore(peer,nodes.callLabel);
  var controlOnly=E('input',{type:'checkbox','class':'as-wp-check',change:function(){refreshOverview(s);}});
  var choose=E('label',{'class':'as-wp-option'},[controlOnly,E('span',{},'仅控制模块，使用客户端声音')]);
  var feedback=E('p',{'class':'as-feedback',role:'status','aria-live':'polite',hidden:true});
  var secure=E('a',{'class':'as-button as-primary as-wp-secure',rel:'noreferrer',hidden:true},'切换到 HTTPS 设备概览');
  function button(label,style,fn){return E('button',{type:'button','class':'as-button '+style,click:fn},label);}
  var ack=button('已核对通话状态','as-secondary',function(){if(uncertain&&ready()&&!current().length){uncertain=false;feedback.hidden=true;paint();}});
  var stop=button('取消准备','as-secondary',function(){if(active&&!active.submitted)finish(active,'已取消，未发送通话指令。','info');});
  var micConfig={audio:{channelCount:1,echoCancellation:true,noiseSuppression:true,autoGainControl:false},video:false};
  var resume=button('恢复声音','as-secondary',function(){return recover(active,true);});
  var mute=button('麦克风静音','as-secondary',function(){
   var x=active;if(!x||!x.live||x.closed)return;
   x.muted=!x.muted;x.track.enabled=!x.muted;
   if(!x.muted)recover(x,true);
   paint();
  });
  var keys=button('按键','as-secondary',function(){if(active&&active.live){active.pad=!active.pad;paint();}});
  var pad=E('div',{'class':'as-wp-pad',hidden:true,role:'group','aria-label':'通话按键',style:'display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:6px;max-width:18rem;margin:10px auto'});
  var tones='123456789*0#'.split('').map(function(digit){
   var key=button(digit,'as-secondary',async function(){
    var x=active,c=target();
    if(!x||!x.live||x.closed||x.sending||!x.pad||busy||otherBusy||!c||x.id!==c.id||c.state!=='active')return;
    x.sending=true;paint();
    try{var r=await control('dtmf',digit,x.id,'');if(!r||!r.ok||r.error)throw Error();}
    catch(_){if(x===active)note('本次按键未确认，请听语音提示，不会自动重试。','error');}
    finally{x.sending=false;paint();}
   });
   pad.appendChild(key);return key;
  });
  var missed=E('details',{'class':'as-wp-options',hidden:true}),missedSig='';
  function recent(){
   var items=s.calls&&s.calls.missed||[];
   missed.hidden=!!(active||current().length||!items.length);
   if(missed.hidden||missedSig===JSON.stringify(items))return;
   missedSig=JSON.stringify(items);
   missed.replaceChildren(E('summary',{},'最近未接来电 · '+items.length));
   items.forEach(function(m){
    var action=button('填入号码','as-text-button',function(){
     if(active||current().length||number.disabled||!ready())return;
     number.value=m.number;number.dispatchEvent(new Event('input',{bubbles:true}));number.focus();paint();
    });
    action.hidden=!/^\+?[0-9]{3,20}$/.test(m.number||'');
    var when=String(m.ended_at||'').replace('T',' ').slice(0,16);
    missed.appendChild(E('div',{'class':'as-buttons'},[E('strong',{},m.number||'号码隐藏'),E('span',{'class':'as-caption'},when),action]));
   });
  }
  function watchTrack(x){
   x.track.onended=function(){
    if(x!==active||x.closed)return;
    if(!x.submitted){finish(x,'麦克风已断开，未接听或拨号。','error');return;}
    recover(x,false);
   };
   x.track.onmute=function(){
    paint();clearTimeout(x.muteWatch);
    x.muteWatch=setTimeout(function(){
     if(x===active&&x.live&&!x.muted&&x.track.muted)
      note('麦克风暂时没有输入，请检查设备或点恢复声音。','error');
    },1500);
   };
   x.track.onunmute=function(){clearTimeout(x.muteWatch);if(x===active)recover(x,false);paint();};
  }
  // Keep the same WebSocket, media owner and call ID. Reopening the input
  // must never submit another call command or unmute an intentionally muted mic.
  async function recover(x,manual){
   if(!x||x!==active||x.closed||!x.submitted||x.recovering)return;
   if(!manual&&((x.retries||0)>=3||document.hidden))return;
   x.recovering=true;clearTimeout(x.retry);
   try{
    if(x.ctx.state!=='running')await x.ctx.resume();
    if(x!==active||x.closed||x.muted)return;
    if(x.track.readyState!=='live'||manual&&x.track.muted||x.micStall){
     if(!manual)x.retries=(x.retries||0)+1;
     var stream=await navigator.mediaDevices.getUserMedia(micConfig);
     var next=stream.getAudioTracks()[0],src;
     try{
      if(x!==active||x.closed||x.muted||!x.live||!next||next.readyState!=='live')return;
      next.enabled=false;
      src=x.ctx.createMediaStreamSource(stream);src.connect(x.node);
      x.track.onended=x.track.onmute=x.track.onunmute=null;
      x.track.stop();x.source.disconnect();
      x.stream=stream;x.track=next;x.source=src;watchTrack(x);next.enabled=true;
      stream=null;
     }finally{if(stream)stream.getTracks().forEach(function(t){t.stop();});}
    }
    if(x===active&&x.track.readyState==='live'&&x.ctx.state==='running')feedback.hidden=true;
   }catch(_){if(x===active)note('声音已中断，请检查麦克风和浏览器权限后点恢复声音。','error');}
   finally{x.recovering=false;if(x===active)paint();}
  }
  function visible(){if(!document.hidden&&active&&active.live)recover(active,false);}
  group.appendChild(mute);group.appendChild(keys);
  card.appendChild(pad);card.appendChild(missed);
  group.appendChild(stop);group.appendChild(resume);
  card.appendChild(secure);card.appendChild(feedback);card.appendChild(ack);
  card.appendChild(E('details',{'class':'as-wp-options'},[E('summary',{},'通话方式'),choose]));
  try{
   var transfer=window.sessionStorage.getItem('airsim-redial');
   window.sessionStorage.removeItem('airsim-redial');
   if(transfer&&window.location.hash==='#as-overview-phone'){
    var intent=JSON.parse(transfer);
    if(intent.id&&Date.now()>=intent.time&&Date.now()-intent.time<45000){
     rpc.declare({object:'airsim',method:'call_history',expect:{},reject:true})().then(function(r){
      if(!r.ok||!Array.isArray(r.rows)||disposed||active||number.value||current().length||Date.now()-intent.time>45000)return;
      var call=r.rows.find(function(item){return item.id===intent.id;});
      if(!call||!/^\+?[0-9]{3,20}$/.test(call.number||''))return;
      number.value=call.number;number.dispatchEvent(new Event('input',{bubbles:true}));number.focus();paint();
     }).catch(function(){});
    }
   }
  }catch(_){}
  if(window.location.hash==='#as-overview-phone' && window.requestAnimationFrame){
   window.requestAnimationFrame(function(){if(!disposed)card.scrollIntoView({block:'center'});});
  }
  function note(text,kind){feedback.className='as-feedback as-feedback-'+kind;feedback.hidden=false;feedback.textContent=text;}
  function current(){return (s.calls&&Array.isArray(s.calls.calls)?s.calls.calls:[]).filter(function(c){return c&&c.state!=='ended';});}
  // Authenticated greeting only. No audio, microphone or call operation.
  var probe=null, lastProbe=0, webFailed=false;
  function probeWeb() {
   if(!nodes.webHealth || disposed || active || busy || probe)return;
   if(!canTalk(s)){nodes.webHealth.textContent='当前入口不可用，请用已配置的 HTTPS 地址';return;}
   if(Date.now()-lastProbe<(webFailed?15000:60000))return;
   lastProbe=Date.now();
   nodes.webHealth.textContent='检查语音连接…';
   var socket, timer, done=false;
   function finish(ok){
    if(done)return;
    done=true; clearTimeout(timer);probe=null;
    if(socket)socket.close();
    if(disposed || active)return;
    webFailed=!ok;
    nodes.webHealth.textContent=ok?'已验证语音连接':'连接失败，请检查 HTTPS 入口或重新登录';
    paint();
   }
   try{
    socket=new WebSocket('wss://'+window.location.host+L.url('airsim-webphone'),'airsim-pcm-v1');
    probe=socket;
    socket.onmessage=function(e){
     try{finish(socket.protocol==='airsim-pcm-v1' && JSON.parse(e.data).state==='ready');}catch(_){finish(false);}
    };
    socket.onclose=socket.onerror=function(){finish(false);};
    timer=setTimeout(function(){finish(false);},5000);
   }catch(_){finish(false);}
  }
  function ready(){return !stale&&Date.now()-fresh<9000&&s.running&&s.agent&&s.agent.reachable&&s.calls&&s.calls.available&&Array.isArray(s.calls.calls);}
  function available(){return ready()&&s.audio_available===true&&canTalk(s)&&!webFailed&&!(s.audio&&s.audio.active)&&!(s.gateway&&s.gateway.pcm_active);}
  function normalized(){return number.value.trim().replace(/[ ()-]/g,'');}
  function ringing(c){return c&&c.direction==='incoming'&&['incoming','waiting','ringing'].indexOf(c.state)>=0;}
  function target(){
   var cs=current();
   if(!ready()||cs.length!==1||!/^mu300-[A-Za-z0-9-]{1,100}$/.test(cs[0].id))return null;
   if(nodes.callSelect.value!==cs[0].id || (active && active.id && active.id!==cs[0].id))return null;
   return cs[0];
  }
  function closePopup(){
   if(!popup)return;
   clearTimeout(expiry);
   var el=popup.el;
   popup=null;
   if(el.open&&el.close)el.close();
   el.remove();
  }
  function incomingID(){
   var cs=current();
   return ready()&&cs.length===1&&ringing(cs[0])&&/^mu300-[A-Za-z0-9-]{1,100}$/.test(cs[0].id)?cs[0].id:'';
  }
  // Bind each dialog to one call. An old button must never answer the next call.
  function makePopup(id){
   var p={id:id};
   function dismiss(){
    if(p!==popup)return;
    dismissed=id;
    closePopup();
   }
   function chooseAction(key){
    if(disposed||popup!==p||active||busy||otherBusy||incomingID()!==id||p[key].disabled)return;
    nodes.callSelect.value=id;
    refreshOverview(s);
    if(popup!==p||buttons[key].disabled||!target())return;
    dismiss();
    buttons[key].click();
    if(card.scrollIntoView)card.scrollIntoView({block:'center'});
   }
   var collapse=button('收起','as-wp-collapse',dismiss);
   collapse.setAttribute('autofocus','');
   collapse.setAttribute('title','只收起来电提示，不会挂断');
   p.answer=button('接听','as-wp-accept',function(){chooseAction('answer');});
   p.hangup=button('挂断','as-wp-reject',function(){chooseAction('hangup');});
   p.link=E('a',{'class':'as-button as-wp-accept',rel:'noreferrer',hidden:true},'切换 HTTPS');
   p.peer=E('strong',{'class':'as-wp-peer',id:'as-wp-peer',dir:'auto'});
   p.hint=E('p',{'class':'as-wp-hint',id:'as-wp-hint'});
   p.el=E('dialog',{'class':'as-wp-popup',role:'alertdialog','aria-modal':'true',
    'aria-labelledby':'as-wp-heading as-wp-peer','aria-describedby':'as-wp-hint',
    cancel:function(e){e.preventDefault();dismiss();}},[
    E('div',{'class':'as-wp-top'},[E('span',{id:'as-wp-heading'},'SIM 来电'),collapse]),
    E('div',{'class':'as-wp-icon','aria-hidden':'true'}),p.peer,p.hint,
    E('div',{'class':'as-wp-actions'},[p.answer,p.link,p.hangup])
   ]);
   card.appendChild(p.el);
   return p;
  }
  function syncPopup(){
   var id=incomingID(),legacy=!!controlOnly.checked;
   if(ready()&&!current().length){dismissed='';lastIncoming='';}
   if(id&&id!==lastIncoming){
    lastIncoming=id;
    if(!uncertain&&!otherBusy){nodes.callFeedback.hidden=true;feedback.hidden=true;}
   }
   if(popup&&(id!==popup.id||active||id===dismissed))closePopup();
   if(disposed||!id||active||id===dismissed)return;
   // The first render runs before LuCI attaches the overview.
   if(!card.isConnected){
    if(!opening&&window.requestAnimationFrame){
     opening=true;
     window.requestAnimationFrame(function(){opening=false;if(!disposed&&card.isConnected)paint();});
    }
    return;
   }
   var p=popup||(popup=makePopup(id));
   clearTimeout(expiry);
   expiry=setTimeout(function(){if(!disposed&&p===popup)paint();},Math.max(1,9001-(Date.now()-fresh)));
   var caller=current()[0].number||'号码隐藏';
   if(p.peer.textContent!==caller)p.peer.textContent=caller;
   p.answer.disabled=!!(busy||otherBusy||uncertain||(!legacy&&!available()));
   p.hangup.disabled=!!(busy||otherBusy);
   p.answer.hidden=!secure.hidden;
   p.link.hidden=secure.hidden;
   if(!secure.hidden)p.link.href=secure.href;
   p.hint.textContent=legacy?'已选择仅控制模块，声音由客户端处理。':
    !secure.hidden?'请在 HTTPS 概览中接听，切换后需重新确认。':
    uncertain?'请先核对上一通电话的状态。':
    p.answer.disabled?nodes.dialHelp.textContent:'接听后使用本机麦克风和扬声器';
   if(!p.el.open){
    if(p.el.showModal)p.el.showModal();
    else p.el.setAttribute('open','');
   }
  }
  function paint(){
   if(disposed)return;
   var cs=current(),c=target(),incoming=ringing(c),can=!!available(),talk=canTalk(s)&&!webFailed;
   var legacy=!!controlOnly.checked;
   secure.hidden=true;
   controlOnly.disabled=!!(active||busy||uncertain||otherBusy);
   stop.hidden=!active||active.submitted;
   var live=!!(active&&active.live),broken=!!(live&&!active.muted&&(active.track.readyState!=='live'||active.track.muted||active.micStall));
   resume.hidden=!(active&&active.ctx&&active.submitted&&(active.ctx.state!=='running'||broken));
   resume.disabled=!!(active&&active.recovering);
   mute.hidden=keys.hidden=!live;
   mute.textContent=live&&active.muted?'开启麦克风':'麦克风静音';
   keys.textContent=live&&active.pad?'收起按键':'按键';
   pad.hidden=!(live&&active.pad);
   pad.style.display=pad.hidden?'none':'grid';
   tones.forEach(function(k){k.disabled=!!(!live||active.sending||busy||otherBusy||!c||c.state!=='active'||active.id!==c.id);});
   recent();
   ack.hidden=!uncertain;ack.disabled=!!(!ready()||cs.length||active||busy);
   nodes.dialEntry.hidden=nodes.dialLabel.hidden=!!(cs.length||active);
   nodes.callSelect.hidden=nodes.callLabel.hidden=!cs.length||!!c;
   peer.hidden=!c&&!active;
   peer.textContent=c&&c.number||active&&active.display||'号码隐藏';
   answer.hidden=!!active||!!(c&&!incoming);
   group.hidden=!cs.length&&!active;
   nodes.dialCopy.textContent=legacy?'仅控制模块，通话声音由已连接的客户端处理。':
    active?'当前通话使用浏览器声音。':incoming?'有新来电，可在这里直接接听。':
    cs.length?'请核对通话状态后操作。':'来电时会自动弹出接听窗口。';
   nodes.dialHelp.textContent=legacy?'通话可能产生运营商费用。':'首次接听或拨号请允许麦克风。通话时请留在本页，可能产生通话费。';
   if(legacy){syncPopup();return;}
   number.disabled=!!(active||busy||uncertain||cs.length||otherBusy||!talk);
   dial.disabled=!!(number.disabled||!can||!/^\+?[0-9]{3,20}$/.test(normalized()));
   answer.disabled=!!(!can||busy||active||!incoming||uncertain||otherBusy);
   if(active)nodes.callSelect.disabled=true;
   end.disabled=!!(otherBusy||busy||!ready()||!nodes.callSelect.value||active&&(!active.id||!c));
   if(!otherBusy)end.textContent=busy?'正在挂断…':'挂断';
   if(active){
    var quiet=s.audio && Array.isArray(s.audio.diagnosis) && s.audio.diagnosis.indexOf('down_sustained')>=0;
    nodes.callStatus.textContent=active.label+(quiet?' · 对端持续安静，请核对声音':'')+' · '+(active.muted?'麦克风已手动静音。':broken?'麦克风中断，请点恢复声音。':active.info);
   }else if(!talk){
    var origin=s.webphone_origin||'';
    if(/^https:\/\/[a-z0-9.-]+(?::[1-9][0-9]{0,4})?$/.test(origin)&&origin!==window.location.origin){
     secure.href=origin+L.url('admin','services','airsim','overview')+'#as-overview-phone';secure.hidden=false;
     nodes.dialHelp.textContent='请通过已配置的 HTTPS 管理地址打开本页，登录后即可接听。';
    }else if(webFailed)nodes.dialHelp.textContent='网页电话连接失败，15 秒后自动重试。可展开通话方式使用客户端声音。';
    else nodes.dialHelp.textContent=origin?'请在支持麦克风和音频处理的新版 Safari 或 Chrome 中打开。':'网页语音服务未就绪。可展开通话方式选择仅控制模块。';
   }else if(ready()&&!s.audio_available) nodes.dialHelp.textContent='模块音频尚未就绪，请检查设备状态。';
   else if(ready()&&!can)nodes.dialHelp.textContent='语音通道正在使用中，网页不会抢占手机音频。';
   else if(cs.length>1)nodes.dialHelp.textContent='多路通话请在客户端处理。挂断只针对选中的通话。';
   else if(!active&&cs.length===1&&!incoming&&c&&c.state==='active')nodes.dialHelp.textContent='通话已在其他设备接通，网页不会接管声音。';
   syncPopup();
  }
  function update(next,locked){
   if(disposed)return;
   if(s!==next){s=next||{};fresh=Date.now();stale=false;}
   otherBusy=locked;
   probeWeb();
   if(active&&!active.submitted&&active.requested&&incomingID()!==active.requested){
    var pending=active;
    active=null;closeMedia(pending);
    note('来电状态已变化，已停止准备，未发送接听指令。','info');
   }
   if(ready()&&current().length)wasLive=true;
   if(ready()&&!current().length&&wasLive&&!active){wasLive=false;uncertain=false;}
   paint();
  }
  async function refresh(){
   if(disposed||refreshing)return;
   refreshing=true;
   try{
    var next=await statusRPC();
    if(disposed)return;
    refreshOverview(next||{});
   }catch(_){stale=true;}
   finally{refreshing=false;paint();}
  }
  function finish(x,msg,kind){
   if(active!==x)return;
   active=null;closeMedia(x);refreshOverview(s);
   if(msg)note(msg,kind||'info');
   paint();refresh();
  }
  async function hangup(){
   var c=target();if(!c||busy||end.disabled)return;
   var id=c.id, x=active;busy=true;paint();
   try{
    var result=await control('hangup','',id,'');
    if(!result||result.ok!==true||result.error)throw Error('unconfirmed');
    if(x&&x===active)finish(x);
    stale=true;note('所选通话已结束。','success');
   }catch(_){note('暂未确认挂断结果，请查看通话状态。','error');}
   finally{busy=false;await refresh();paint();}
  }
  function fail(x,msg,unknown){
   if(active!==x)return;
   if(unknown)uncertain=true;
   finish(x,msg,'error');
  }
  async function start(action){
   if(disposed||active||busy||uncertain||otherBusy||!available())return;
   var chosen=target(),num=normalized();
   if(action==='answer'&&!ringing(chosen))return;
   if(action==='dial'&&(current().length||!/^\+?[0-9]{3,20}$/.test(num)))return;
   var cmd=action==='answer'?{action:'answer',call_id:chosen.id}:{action:'dial',number:num,operation_id:token()};
   var x=active={label:'准备中',requested:cmd.call_id,display:action==='dial'?num:chosen.number||'号码隐藏',info:'请允许使用麦克风。',submitted:false,closed:false,live:false};
   nodes.callFeedback.hidden=true;feedback.hidden=true;paint();
   function disconnected(ws){
    if(x!==active||x.closed||ws!==x.ws)return;
    ws.onclose=ws.onerror=ws.onmessage=null;
    ws.close();
    if(!x.live&&!x.reconnecting || !x.id || !x.grant || busy){lost();return;}
    if(!x.reconnecting){x.deadline=Date.now()+22500;x.attempt=0;}
    clearTimeout(x.timer);
    clearInterval(x.watch);
    x.live=false;x.reconnecting=true;x.pad=false;
    x.track.enabled=false;
    x.node.port.postMessage({type:'capture',enabled:false,flush:true});
    var delay=[160,440,950,2100,3800,4800,5000,5000][x.attempt++];
    if(!delay||Date.now()+delay>=x.deadline){lost();return;}
    x.label='正在恢复网页语音';x.info='只恢复本次通话，不会重新拨号或接听。';paint();
    x.reconnectTimer=setTimeout(function(){
     if(x.closed||x!==active)return;
     if(Date.now()>=x.deadline||busy){lost();return;}
     try{connect(true);}catch(_){lost();}
    },delay);
   }
   function lost(){
    if(x!==active)return;
    if(x.id)fail(x,'网页语音已断开，电话可能仍在进行。请查看状态，需要结束时点挂断。');
    else if(x.submitted)fail(x,'通话结果未确认，请先核对状态，不要重复拨号。',true);
    else fail(x,'未连接网页语音，未发送通话指令。请检查 HTTPS 登录和网络。');
   }
   x.timer=setTimeout(lost,30000);
   try{
    var AC=window.AudioContext||window.webkitAudioContext;
    var ctx=x.ctx=new AC({latencyHint:'interactive'});
    if(!ctx.audioWorklet)throw Error('unsupported');
    var mic=navigator.mediaDevices.getUserMedia(micConfig).then(function(stream){
     if(x.closed)stream.getTracks().forEach(function(t){t.stop();});else x.stream=stream;
    });
    // Read the saved mic level once per call, never the slider draft.
    var volume=statusRPC().then(function(st){return st&&st.audio;}).catch(function(){return null;});
    var prepared=await Promise.all([mic,ctx.resume(),ctx.audioWorklet.addModule(L.resource('view/airsim/webphone_pcm.js')),volume]);
    x.gainDB=(prepared[3]||s.audio||{}).web_uplink_gain_db;
    if(x.closed)return;
    if(ctx.state!=='running')throw Error('suspended');
    x.track=x.stream.getAudioTracks()[0];
    if(!x.track||x.track.readyState!=='live')throw Error('no mic');
    x.track.enabled=false;
    watchTrack(x);
    x.node=new AudioWorkletNode(ctx,'airsim-phone-pcm',{numberOfInputs:1,numberOfOutputs:1,outputChannelCount:[1],channelCount:1,channelCountMode:'explicit'});
    x.node.onprocessorerror=lost;
    x.source=ctx.createMediaStreamSource(x.stream);
    x.source.connect(x.node);x.node.connect(ctx.destination);
    ctx.onstatechange=function(){
     paint();
     if(x===active&&x.live&&ctx.state!=='running'&&(x.resumes||0)<3){
      x.resumes=(x.resumes||0)+1;clearTimeout(x.retry);x.retry=setTimeout(visible,300);
     }
    };
    x.info='正在核对登录权限和通话状态。';paint();
    x.node.port.onmessage=function(ev){
     var wire=x.ws;
     x.lastMicFrame=Date.now();
     if(x.micStall){x.micStall=false;paint();}
     if(x.live&&!x.closed&&wire&&wire.readyState===1&&wire.bufferedAmount<6*320)wire.send(x.muted?new ArrayBuffer(320):ev.data);
    };
    var connect=function(resuming){
    var ws=x.ws=new WebSocket('wss://'+window.location.host+L.url('airsim-webphone'),'airsim-pcm-v1');
    ws.binaryType='arraybuffer';
    ws.onclose=ws.onerror=function(){disconnected(ws);};
    if(resuming)x.timer=setTimeout(function(){disconnected(ws);},Math.min(6500,Math.max(1,x.deadline-Date.now())));
    var sentResume=false;
    ws.onmessage=function(evt){
     if(x.closed||ws!==x.ws||x!==active)return;
     if(evt.data instanceof ArrayBuffer){
      if(x.id&&!x.reconnecting&&evt.data.byteLength===320){x.lastFrame=Date.now();x.node.port.postMessage(evt.data,[evt.data]);}
      return;
     }
     var m;
     try{m=JSON.parse(evt.data);}catch(_){lost();return;}
     if(m.state==='ready'&&resuming&&!sentResume){
      sentResume=true;
      ws.send(JSON.stringify({action:'resume',call_id:x.id,operation_id:x.grant}));
      return;
     }
     if(m.state==='ready'&&!resuming&&!x.submitted){
      if(!available()||(action==='dial'?current().length:!ringing(target())||target().id!==cmd.call_id)){
       fail(x,'通话状态已变化，未提交操作。');return;
      }
      clearTimeout(x.timer);x.timer=setTimeout(lost,65000);
      x.submitted=true; x.label=action==='dial'?'正在拨号':'正在接听';x.info='等待模块确认，请勿重复操作。';
      ws.send(JSON.stringify(cmd));paint();return;
     }
     if(m.state==='error'){
      if(resuming){if(m.code==='busy'||m.code==='media'){disconnected(ws);return;}lost();return;}
      var texts={busy:'语音通道忙或登录已失效，未发起新的通话。',invalid:'请求无效，未发起通话。',stale:'通话状态已变化，请重新查看。',taken:'通话已由其他设备处理，未接入网页声音。',media:'通话已提交，但未能连接声音。请核对状态，需要结束时点挂断。',changed:'通话已切换或状态无法确认，网页声音已断开。',uncertain:'通话结果未确认，请先核对状态，不要重复拨号。'};
      fail(x,texts[m.code]||'语音服务暂不可用，请核对通话状态。',m.code==='uncertain');return;
     }
     if(m.state==='submitting')return;
     if(!/^mu300-[a-zA-Z0-9-]{1,100}$/.test(m.call_id)||(x.id&&m.call_id!==x.id)||(cmd.call_id&&m.call_id!==cmd.call_id)){lost();return;}
     if(m.state==='accepted'){
      if(resuming&&(!sentResume||m.resume_id!==x.grant)){lost();return;}
      if(/^[0-9a-f]{32}$/.test(m.resume_id||''))x.grant=m.resume_id;
      x.id=m.call_id;x.info='正在连接通话声音。';refresh();}
     else if(m.state==='ended'){finish(x,'通话已结束，麦克风已释放。','success');return;}
     else if(m.state==='active'||m.state==='dialing'||m.state==='ringing'||m.state==='alerting'){
      if(!x.id||(resuming&&m.state!=='active')){lost();return;}
      x.reconnecting=false;clearInterval(x.watch);x.lastMicFrame=x.lastFrame=Date.now();x.micStall=false;
      x.watch=setInterval(function(){
       if(x!==active||!x.live||x.ws!==ws)return;
       const now=Date.now();
       if(now-x.lastFrame>4200){disconnected(ws);return;}
       if(!document.hidden&&!x.muted&&now-x.lastMicFrame>2600){
        x.micStall=true;paint();
        if(!x.recovering&&(x.autoFixes||0)<2){x.autoFixes=(x.autoFixes||0)+1;recover(x,false);}
       }
      },600);
      clearTimeout(x.timer);x.live=m.state==='active';
      x.track.enabled=x.live&&!x.muted;if(x.live&&x.track.readyState!=='live')recover(x,false);x.node.port.postMessage({type:'capture',enabled:x.live,gainDB:x.gainDB});
      x.label=x.live?'通话中':'等待接听';x.info=x.live?(x.muted?'声音已接入此浏览器，麦克风已静音。':'声音已接入此浏览器，麦克风已开启。'):'等待对方接听，可听到模块回铃音。';
     }else{lost();return;}
     if(resuming&&x.live)recover(x,false);
     paint();
    };
    };
    connect(false);
   } catch(e){
    if(x.closed)return;
    fail(x,e.name==='NotAllowedError'?'麦克风权限未开启，未接听或拨号。请在网站设置中允许使用麦克风。':'麦克风或播放设备未就绪，未发送通话指令。请检查浏览器和音频设备。');
   }
  }
  function leave(){
   if(disposed)return;
   disposed=true;if(probe)probe.close();closePopup();closeMedia(active);active=null;
   if(document.removeEventListener)document.removeEventListener('visibilitychange',visible);
   window.removeEventListener('pagehide',leave);
  }
  if(document.addEventListener)document.addEventListener('visibilitychange',visible);
  window.addEventListener('pagehide',leave);
  return {
   update:update,dispose:leave,
   handles:function(action){return !controlOnly.checked && (action!=='hangup'||!!active);},
   act:function(action){return action==='hangup'?hangup():start(action);}
  };
 }
});
