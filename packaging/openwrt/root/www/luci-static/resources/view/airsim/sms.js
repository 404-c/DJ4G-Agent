'use strict';
'require baseclass';
'require rpc';
'require poll';

// The integrated PDU service owns the AT lock and returns confirmed segment counts.
var listSMS = rpc.declare({ object: 'airsim', method: 'sms_list', params: ['page','query','peer','threads','unread','line'], expect: {}, reject: true, nobatch: true });
var markRead = rpc.declare({object:'airsim',method:'sms_read',params:['id'],expect:{},reject:true,nobatch:true});
var privacySMS = rpc.declare({object:'airsim',method:'sms_privacy',params:['notice'],expect:{},reject:true,nobatch:true});
var showSMS = rpc.declare({ object: 'airsim', method: 'sms_show', params: ['id'], expect: {}, reject: true, nobatch: true });
var sendSMS = rpc.declare({ object: 'airsim', method: 'sms_send', params: ['num', 'text','reply_id','sim_account','confirm_unbound'], expect: {}, reject: true, nobatch: true });
var getPhoneSMSStatus = rpc.declare({ object: 'airsim', method: 'sms_status', expect: {}, reject: true, nobatch: true });
var getJob = rpc.declare({ object: 'airsim', method: 'sms_job', expect: {}, reject: true, nobatch: true });
var delSMS = rpc.declare({ object: 'airsim', method: 'sms_delete', params: ['id'], expect: {}, reject: true, nobatch: true });
var delAllSMS = rpc.declare({ object: 'airsim', method: 'sms_delete_all', params: ['revision'], expect: {}, reject: true, nobatch: true });

return baseclass.extend({
 render: function(split) {
  var page = 1, pages = 1, loading = false, reading = false, checking = false;
  var sending = false, running = false, jobKnown = false, watching = false, uncertain = false;
  var lastPhoneStatus = 0, checkingPhone = false;
  var phoneStatus = E('p', { 'class': 'as-caption', role: 'status' }, '正在检查 AirSIM 手机短信链路…');
  var lastList = 0, signature = '', draft = null, selected = '';
  var list = E('div', { 'class': 'as-sms-list', 'aria-label': '短信列表' });
  var count = E('span', { 'class': 'as-pill as-pill-neutral' }, '读取中');
  var listHint = E('p', { 'class': 'as-caption', role: 'status' }, '正在读取设备短信…');
  var feedback = E('p', { 'class': 'as-feedback', role: 'status', 'aria-live': 'polite', hidden: true });
  var fullTitle = E('strong'), fullBody = E('p', { 'class': 'as-sms-body' });
  var full = E('div', { 'class': 'as-sms-full', hidden: true }, [fullTitle, fullBody]);
  function button(label, action, style) { return E('button', { type: 'button', 'class': 'as-button ' + (style || 'as-secondary'), click: action }, label); }
  function message(kind, value) { feedback.hidden = false; feedback.className = 'as-feedback as-feedback-' + kind; feedback.textContent = value; }
  var currentLine='', lineKnown=false, threadLine='', replyTo=null;
  // One editor per line and peer, only for this page's lifetime.
  var replies=new Map(), composeDraft=null, composeLine='';
  function keepDraft(){
   if(!replyTo){composeDraft={number:number.value,body:body.value,line:composeLine};return;}
   if(body.value)replies.set(replyTo.key,body.value);
   else replies.delete(replyTo.key);
  }
  var backToNew=button('返回新短信',function(){
   if(body.disabled || !replyTo)return;
   keepDraft();clearReply();
   number.value=composeDraft?composeDraft.number:'';
   body.value=composeDraft?composeDraft.body:'';
   composeLine=composeDraft?composeDraft.line:'';
   composeDraft=null;update();body.focus();
  },'as-text-button');
  var rebind=button('改用当前卡',function(){
   if(body.disabled||!currentLine||replyTo||!window.confirm('确认改用当前 SIM 卡？发送前仍会核对号码和内容。'))return;
   composeLine=currentLine;update();
  },'as-text-button');
  var replyHint=E('p',{'class':'as-caption',role:'status',hidden:true});
  var detach=button('改为新短信',function(){
   if(detach.disabled || !replyTo)return;
   if(!window.confirm('取消原卡绑定，保留草稿并改用当前卡？发送前仍需确认。'))return;
   if(composeDraft && (composeDraft.body||composeDraft.number) && !window.confirm('这会覆盖编辑中的新短信，是否继续？'))return;
   replies.delete(replyTo.key);composeDraft=null;composeLine=currentLine;
   clearReply();update();
  },'as-text-button');
  detach.hidden=true;
  function clearReply(){replyTo=null;replyHint.hidden=detach.hidden=true;replyHint.textContent='';}
  function lineName(m){
   if(!m.line || m.line==='unbound')return '原卡未知';
   var warning = !currentLine ? '待核对' : m.line !== currentLine ? '非当前卡' : '';
   return [m.carrier, warning].filter(Boolean).join(' · ');
  }
  var filterVersion=0, thread='', byPeer=false, unreadOnly=false, pushMode='', searchTimer;
  function filterChanged() {
   filterVersion++; page=1; signature=''; selected=''; full.hidden=true; fullBody.textContent='';
   tools.replaceChildren(grouping,unread,refresh);
   list.replaceChildren(); listHint.textContent='正在查找…';
   grouping.textContent=thread?'返回会话':byPeer?'按时间查看':'按号码分组';
   unread.textContent=unreadOnly?'显示全部':'只看未读';
   return refreshList();
  }
  var search=E('input',{type:'search','class':'as-input',placeholder:'搜索号码或短信全文','aria-label':'搜索号码或短信全文',maxlength:120,autocomplete:'off',input:function(){
   clearTimeout(searchTimer);searchTimer=setTimeout(filterChanged,220);
  }});
  var grouping=button('按号码分组',function(){if(thread){thread='';threadLine='';byPeer=true;}else byPeer=!byPeer;return filterChanged();});
  var unread=button('只看未读',function(){unreadOnly=!unreadOnly;return filterChanged();});
  var pushState=E('p',{'class':'as-caption',role:'status'});
  var warning=E('p',{'class':'as-feedback as-feedback-error',role:'status',hidden:true});
  function showPrivacyIssue(code) {
   var reasons={
    pairing:'配对尚未完成，请完成配对或重新配对。',
    revoked:'接收设备已解除配对，请重新配对。',
    key:'短信密钥缺失或无法读取，请用原版 App 重新配对。不会改发明文。',
    binding:'接收设备与密钥不匹配，请核对设备后重新配对。',
    relay:'中继地址不可用，请检查云端连接设置。',
    token:'手机推送尚未注册，请在 App 中确认通知权限和云端连接。',
    privacy:'通知隐私设置无法读取，请检查设备存储和设置文件。'
   };
   var problem=reasons[code];
   warning.hidden=!problem;
   warning.textContent=problem?'短信通知已暂停。'+problem:'';
   return problem || ({disabled:'已关闭云端通知',local:'仅本地模式',registration:'未找到有效的推送注册，请核对 App 配对状态。'})[code] || '';
  }
  function pushLabel(m,fallback){
   if(m.receipt==='pushed')return m.attempts>1?'重试成功 · APNs 已接受':'APNs 已接受';
   if(m.receipt==='duplicate')return '中继已去重 · 未重复推送';
   if(m.receipt==='unknown' || m.notification==='accepted' && !m.receipt)return '中继已接收 · 推送结果未知';
   if(m.notification==='pending' && m.attempts>0)return m.next_ms>0?'等待重试':'通知重试已结束';
   return fallback;
  }
  function pushDetail(m){
   var reason=({apns_failed:'苹果推送失败',network:'中继连接失败',timeout:'中继超时',rate_limit:'中继限流',unauthorized:'中继认证失败',
    rejected:'中继拒绝请求',relay_unavailable:'中继暂不可用',sim_changed:'SIM 卡已变更',destination_changed:'接收方或隐私设置已变化',
    relay:'中继未配置',payload:'通知生成失败',token:'未注册推送',key:'推送密钥不可用',binding:'配对不匹配',privacy:'隐私配置不可用',
    pairing:'配对未完成',registration:'推送注册不可用',revoked:'配对已解除',configuration:'配置不可用',disabled:'已关闭通知',local:'仅本地模式'})[m.receipt];
   function when(v){return new Date(v).toLocaleString();}
   var parts=[reason,m.attempts>0?'已重试 '+Math.max(0,m.attempts-1)+' 次':'',m.last_ms>0?'上次尝试 '+when(m.last_ms):''];
   if(m.notification==='pending' && m.next_ms>0)parts.push('下次重试 '+when(m.next_ms));
   else if(m.notification==='pending' && m.attempts>0)parts.push('已到重试时限，不再重试');
   if(m.notification==='accepted')parts.push('通知回执不代表手机已显示或已读');
   var text=parts.filter(Boolean).join(' · ');
   return E('details',{'class':'as-sms-notice',hidden:!text},[E('summary',{},'通知详情'),E('p',{'class':'as-caption'},text)]);
  }
  function receiptText(m) {
   var clean=({released:'模块已清理',deferred:'模块清理待复核',retained:'模块已保留',unknown:'模块清理未确认'})[m.cleanup];
   var push=({accepted:'中继已接收',pending:'通知待发送',blocked:'通知已停发',failed:'通知重试已结束',expired:'通知已过期',rejected:'中继未接收',history:'历史补收 · 不推送'})[m.notification];
   var stamp=String(m.time||'').replace(/^(\d{4}-\d{2}-\d{2})T(\d{2}:\d{2}):\d{2}.*$/,'$1 $2');
   return [stamp,m.line?lineName(m):'',clean,m.synced?'手机已确认保存':'',pushLabel(m,push)].filter(Boolean).join(' · ') || '时间未知';
  }
  var privacy=button('仅提醒',async function(){
   if(privacy.disabled||!pushMode||pushMode==='off')return;
   var notice=pushMode!=='notice';
   if(!window.confirm(notice?'通知只显示收到新短信，手机中可能出现一条占位提醒。原文可在本页查看。切换后待发通知将停止。':'恢复按配对设置推送。未协商加密的旧配对会将正文和验证码发送给中继。切换后待发通知将停止。'))return;
   privacy.disabled=true;
   try {var result=await privacySMS(notice);if(!result||!result.ok)throw Error();await refreshList();}
   catch(_){pushState.textContent='设置未确认，请刷新核对。';}finally{privacy.disabled=false;}
  },'as-text-button');
  function verificationCode(text) {
   if (!/(验证码|校验码|动态码|动态密码|\bOTP\b|\bcode\b)/i.test(text)) return '';
   var candidates = text.match(/\b[0-9]{4,8}\b/g) || [];
   // Do not guess between multiple numbers (e.g. an order number and an OTP).
   return candidates.length === 1 ? candidates[0] : '';
  }
  var copy = button('复制验证码', async function() {
   if (full.hidden || !selected) return;
   var code = verificationCode(fullBody.textContent), id = selected;
   if (!code) return;
   try {
    await navigator.clipboard.writeText(code);
    if (selected === id) copy.textContent = '已复制';
   } catch (_) {
    if (selected === id) copy.textContent = '请在正文中手动复制';
   }
  }, 'as-text-button');
  copy.hidden = privacy.hidden = true;
  function valid() {
   return /^\+?[0-9]{1,20}$/.test(number.value.trim()) && body.value.trim().length > 0 && body.value.length <= 1000 && !/[\uD800-\uDFFF\x00-\x08\x0B\x0C\x0E-\x1F\x7F]/.test(body.value);
  }
  function update() {
   var locked = sending || running || uncertain || !!draft;
   number.disabled = locked || !!replyTo;detach.disabled=locked; body.disabled = locked;
   backToNew.hidden=!replyTo;backToNew.disabled=locked;
   rebind.hidden=!!replyTo||!composeLine||composeLine===currentLine||!currentLine;
   rebind.disabled=locked;
   send.disabled = locked || checking || !jobKnown || !valid();
   confirm.disabled = sending || running || checking || uncertain || !jobKnown || !draft;
   cancel.disabled = sending;
   ack.hidden = !uncertain; ack.disabled = sending || running || !jobKnown;
   counter.textContent = body.value.length + ' 字' + (body.value.length > 70 ? ' · 将按长短信分条发送' : '');
   previous.disabled = loading || page <= 1; next.disabled = loading || page >= pages;
   refresh.disabled = loading;
  }
  async function refreshPhoneStatus() {
   if (checkingPhone) return;
   checkingPhone = true;
   try {
    var r = await getPhoneSMSStatus();
    if (!r || !r.available) { phoneStatus.textContent = 'AirSIM 手机短信链路：无法查询，请确认 AirSIM 服务已启动。网页短信与手机同步是不同链路。'; return; }
    var source = r.source === 'native' ? '原生短信池' : r.source === 'native_json' ? '原生 JSON 收件库（SIM 1）' : r.source === 'compat' ? '兼容快照' : '未报告来源';
    if (r.state === 'error') phoneStatus.textContent = 'AirSIM 手机短信链路异常（' + source + '）：短信源不可用、过期或格式异常，已有数据保留。网页可读不代表手机同步正常。';
    else if (r.state === 'waiting') phoneStatus.textContent = 'AirSIM 手机短信链路：等待首次有效读取（' + source + '）。';
    else if (r.state === 'ready') {
     var stamp = Number(r.last_success_at);
     var when = Number.isFinite(stamp) && stamp > 0 ? ' · 最近读取 ' + new Date(stamp * 1000).toLocaleTimeString() : '';
     phoneStatus.textContent = 'AirSIM 手机短信源可读（' + source + '）' + when + '。手机实际同步与后台推送需在客户端确认。';
    } else phoneStatus.textContent = 'AirSIM 手机短信链路：状态未知。';
   } catch (_) { phoneStatus.textContent = 'AirSIM 手机短信链路：状态查询失败，稍后自动重试。'; }
   finally { checkingPhone = false; lastPhoneStatus = Date.now(); }
  }
  async function refreshList() {
   if (loading) return;
   loading = true; update(); var version=filterVersion;
   try {
    var result = await listSMS(String(page),search.value.trim(),thread,byPeer,unreadOnly,threadLine);
    if(version!==filterVersion)return;
    if(!result || !Array.isArray(result.msgs))throw Error();
    lineKnown=typeof result.current_line==='string';
    currentLine=String(result.current_line||'');
    if(!replyTo&&!composeLine&&(body.value||number.value))composeLine=currentLine;
    var issue=showPrivacyIssue(result.issue);
    pushMode=result.mode;
    privacy.hidden=!pushMode||pushMode==='off';
    privacy.textContent=pushMode==='notice'?'恢复按配对推送':'改为仅提醒';
    pushState.textContent=({legacy:'旧配对 · 中继可读正文',encrypted:'配对加密 · 正文仅在手机解密',notice:'仅提醒 · 不推送号码和正文',off:issue||'云端短信通知未就绪'})[pushMode]||'';
    if(pushMode)pushState.textContent+=' · 待推送 '+(result.pending||0)+' · 未成功 '+(result.failed||0);
    if (!result || result.error || !Array.isArray(result.msgs)) throw new Error('unavailable');
    pages = Math.max(1, Number(result.pages) || 1);
    if (page > pages) { page = pages; signature = ''; }
    pager.hidden=pages===1;
    count.textContent = (Number(result.unread) || 0) + ' 条未读';
    listHint.textContent = (thread?thread+' · ':'')+'共 ' + (Number(result.total) || 0) + (byPeer?' 个会话':' 条')+' · 第 ' + page + ' / ' + pages + ' 页 · 自动刷新';
    var current = JSON.stringify([currentLine,result.revision, result.total, result.msgs]);
    if (current !== signature) {
     tools.replaceChildren(grouping,unread,refresh);
     list.replaceChildren();
     result.msgs.forEach(function(m) {
      if (!/^(?:[0-9]{1,6}|[0-9a-f]{32})$/.test(String(m.id))) return;
      if(byPeer){
       var enter=button('查看会话',function(){thread=String(m.peer||'');threadLine=m.line||'';byPeer=false;unreadOnly=false;search.value='';return filterChanged();},'as-text-button');
       enter.disabled=!m.peer;
       list.appendChild(E('article',{'class':'as-sms-item'},[E('strong',{},String(m.peer||'未知号码')),E('span',{'class':'as-caption'},' · '+[lineName(m),m.count+' 条',m.unread+' 未读'].filter(Boolean).join(' · ')),E('p',{'class':'as-sms-preview'},String(m.preview||'')),enter]));
       return;
      }
      var read = button(m.status === 'unread' ? '查看全文 · 标记已读' : '查看全文', function() { return openMessage(String(m.id), String(m.peer || '未知号码')); }, 'as-text-button');
      var del = button('删除', async function() {
       if (!window.confirm('删除这条来自 ' + String(m.peer || '未知号码') + ' 的短信？\n删除后不可恢复。')) return;
       try { var response = await delSMS(String(m.id)); if (!response || !response.ok || response.deleted !== 1) throw Error('请刷新后核对'); if (selected === String(m.id)) { selected = ''; full.hidden = true; fullBody.textContent = ''; } signature = ''; await refreshList(); }
       catch (e) { listHint.textContent = '删除失败：' + (e.message || '未知错误'); }
      }, 'as-text-button');
      var peer = String(m.peer || '');
      var reply = button(m.dir === 'mo' ? '再发短信' : '回复', function() {
       if (body.disabled) { listHint.textContent = '请先处理正在确认的短信。'; return; }

       if(!currentLine){message('error','暂时无法确认当前 SIM 卡，请刷新后再回复。');return;}
       if(m.line && m.line!=='unbound' && m.line!==currentLine){message('error','这条短信来自其他 SIM 卡。请换回原卡后再回复。');return;}
       keepDraft();
       var key=JSON.stringify([currentLine,peer,m.line||'unbound',(!m.line||m.line==='unbound')?m.id:'']);
       body.value=replies.get(key)||'';
       replyTo={key:key,id:String(m.id),account:currentLine,unbound:!m.line||m.line==='unbound',peer:peer};
       replyHint.textContent=replyTo.unbound?'旧短信无法确认原卡。请核对当前 SIM 卡后再发送。':['回复原短信',lineName(m)].filter(Boolean).join(' · ');
       replyHint.hidden=detach.hidden=false;
       number.value = peer; update(); body.focus();
       if (body.scrollIntoView) body.scrollIntoView({block:'center'});
      }, 'as-text-button');
      reply.hidden = !/^\+?[0-9]{1,20}$/.test(peer);
      list.appendChild(E('article', { 'class': 'as-sms-item' }, [
       E('div', { 'class': 'as-sms-meta' }, [E('strong', {}, String(m.peer || '未知号码')), E('span', {}, m.dir === 'mo' ? '已发送' : m.status === 'unread' ? '未读' : '已读')]),
       E('p', { 'class': 'as-caption' }, receiptText(m)),pushDetail(m),
       E('p', { 'class': 'as-sms-preview' }, String(m.preview || '（无预览）')), read, reply, del
      ]));
     });
     if (!result.msgs.length) list.appendChild(E('p', { 'class': 'as-caption' }, (thread||unreadOnly||search.value.trim())?'没有符合条件的短信。':'暂无短信。新短信由设备原生服务自动接收。'));
     else if (!thread&&!byPeer&&!unreadOnly&&!search.value.trim()&&/^[0-9a-f]{32}$/.test(result.revision) && Number.isSafeInteger(result.total) && result.total >= result.msgs.length) {
      var clear = button('清空全部短信', async function() {
       if (clear.disabled || loading || current !== signature || search.value.trim() || thread || byPeer || unreadOnly) return;
       if (!window.confirm('确定清空所有页面共 ' + result.total + ' 条短信？\n删除后无法恢复。如果短信列表有变化，本次清空会取消。')) return;
       clear.disabled = true;
       var cleared = false;
       try {
        var response = await delAllSMS(result.revision);
        cleared = !!(response && response.ok === true && response.deleted === result.total);
        if (cleared) { selected = ''; full.hidden = true; fullBody.textContent = ''; }
       } catch (_) {}
       signature = '';
       await refreshList();
       if (!cleared) listHint.textContent = '未确认清空，列表可能有变化。请刷新核对，不会自动重试。';
      }, 'as-text-button');
      tools.appendChild(clear);
     }
     signature = current;
    }
   } catch (_) { signature=''; tools.replaceChildren(grouping,unread,refresh); listHint.textContent = '短信读取失败，请检查 DJ4G-Agent 服务后刷新。'; }
   finally { loading = false; lastList = Date.now(); update(); if(version!==filterVersion)refreshList(); }
  }
  async function openMessage(id, peer) {
   if (reading) return;
   copy.hidden=true;copy.textContent='复制验证码';
   reading = true; selected = id; full.hidden = false; fullTitle.textContent = peer; fullBody.textContent = '正在读取全文…';
   try {
    var result = await showSMS(id);
    if (!result || !result.ok || typeof result.text !== 'string') throw new Error('unavailable');
    var boundary = result.text.indexOf('\n---\n');
    if (boundary < 0) throw new Error('format');
    if (selected !== id)return;
    fullBody.textContent = result.text.slice(boundary + 5);
    copy.hidden = !verificationCode(fullBody.textContent);
    if(result.unread){
     try{var marked=await markRead(id);if(!marked.ok)throw Error();}catch(_){if(selected===id)fullTitle.textContent=peer+' · 未能标记已读';}
    }
    await refreshList();
   } catch (_) { if (selected === id) fullBody.textContent = '未能读取全文，请重试。'; }
   finally { reading = false; }
  }
  async function checkJob() {
   if (checking || sending) return;
   checking = true; update();
   try {
    var result = await getJob();
    if (!result || result.error && !result.done || !(result.none || result.running || result.done)) throw new Error('unavailable');
    jobKnown = true; running = !!result.running;
    if (running) {
     watching = true;
     message('pending', '设备正在发送短信（已等待 ' + (Number(result.elapsed) || 0) + ' 秒）。请勿重复发送。');
    } else if (watching) {
     watching = false;
     if (result.done && result.ok) message('success', '设备发送任务已提交运营商，不代表对方已收到。请核对已发送记录；草稿已保留。');
     else { uncertain = true; message('error', '未取得成功提交回执。请先核对已发送记录和对方收件情况，不要直接重发。'); }
     await refreshList();
    }
   } catch (_) {
    jobKnown = false;
    if (watching || running) uncertain = true;
    message('error', '无法确认设备发送任务状态，已暂停发送。网络恢复后自动查询，不会自动重发。');
   } finally { checking = false; update(); }
  }
  function prepare() {
   if (send.disabled || !valid()) return;
   if(lineKnown && !currentLine){message('error','暂时无法确认当前 SIM 卡，请刷新后再发送。');return;}
   if(!replyTo && composeLine && composeLine!==currentLine){message('error','SIM 卡已变化，草稿已保留。请核对后选择改用当前卡。');return;}
   if(replyTo && (replyTo.invalid || replyTo.account!==currentLine || replyTo.peer!==number.value.trim())){message('error','发送线路或号码已变化，请重新选择原短信。');return;}
   if(replyTo && replyTo.unbound && !window.confirm('此记录没有原卡信息。确认使用当前 SIM 卡回复？'))return;
   draft = {number:number.value.trim(),text:body.value,replyID:replyTo?replyTo.id:'',account:currentLine,unbound:!!(replyTo&&replyTo.unbound)};
   confirmationText.textContent = '确认发送至 ' + draft.number + '？将使用 DJ4G 的 SIM 卡，可能产生短信费用。';
   confirmationBody.textContent = draft.text;
   confirmation.hidden = false; update(); confirm.focus();
  }
  async function submit() {
   if (confirm.disabled || !draft || sending) return;
   if(draft.account!==currentLine){draft=null;confirmation.hidden=true;message('error','SIM 卡已变化，请重新确认。');update();return;}
   sending = true; update(); message('pending', '正在提交短信，请勿重复操作…');
   try {
    var result = await sendSMS(draft.number, draft.text,draft.replyID,draft.account,draft.unbound);
    if (result && result.ok === true && result.sent === true && Number.isInteger(result.segments) && result.segments > 0 && !result.uncertain && !result.error) {
     if(replyTo)replies.delete(replyTo.key);
     clearReply(); number.value=composeDraft?composeDraft.number:'';body.value=composeDraft?composeDraft.body:'';
     composeLine=composeDraft?composeDraft.line:'';composeDraft=null;
     message('success', '已确认提交 ' + result.segments + ' 段短信，不代表对方已收到。');
    } else if (result && result.sent === false && result.uncertain === false && !result.segments) {
     if(result.line_changed){
      if(replyTo)replyTo.invalid=true;
      currentLine='';lineKnown=true;
      await refreshList();
     }
     message('error', result.line_changed ? '原短信或 SIM 卡已变化，本次未提交。请刷新核对，草稿已保留。' : result.busy ? '设备忙，本次短信未提交。草稿已保留。' : '短信未提交，请检查号码、短信中心和模块状态。草稿已保留。');
    } else if (result && result.uncertain === true && Number.isInteger(result.segments) && result.segments > 0) {
     uncertain = true;
     message('error', '已确认提交 ' + result.segments + ' 段，其余分段未确认。草稿已保留，请勿整条重发。');
    } else if (result && result.ok && result.started) {
     running = true; watching = true;
     message('pending', '短信已排入设备发送任务，正在等待基带确认。');
    } else if (result && result.busy) {
     running = true; watching = true;
     message('info', '设备已有发送任务，本次短信未提交。请等待任务结束后重新确认。');
    } else {
     uncertain = true;
     message('error', '短信提交未获确认。草稿已保留，请先核对记录和收件情况，再决定是否重试。');
    }
   } catch (_) {
    uncertain = true; jobKnown = false; watching = true;
    message('error', '提交时连接中断，发送结果待确认。不会自动重发，请先核对已发送记录。');
   } finally { sending = false; draft = null; confirmation.hidden = true; update(); }
  }
  function editCompose(){
   if(!replyTo){
    if(!number.value&&!body.value)composeLine='';
    else if(!composeLine)composeLine=currentLine;
   }
   update();
  }
  var number = E('input', { id: 'as-sms-number', type: 'tel', inputmode: 'tel', autocomplete: 'off', maxlength: 21, 'class': 'as-dial-input as-sms-recipient', placeholder: '输入手机号码或服务号码', input: editCompose });
  var body = E('textarea', { id: 'as-sms-text', rows: 3, maxlength: 1000, 'class': 'as-sms-input', placeholder: '输入短信内容', 'aria-describedby': 'as-sms-help', input: editCompose });
  var counter = E('span', { 'class': 'as-caption' });
  var send = button('发送短信', prepare, 'as-primary');
  var confirm = button('确认发送', submit, 'as-primary');
  var cancel = button('返回编辑', function() { if (sending) return; draft = null; confirmation.hidden = true; update(); });
  var ack = button('已核对结果，继续编辑', function() { if (ack.disabled) return; uncertain = false; feedback.hidden = true; update(); });
  var confirmationText = E('p'), confirmationBody = E('p', { 'class': 'as-sms-body' });
  var confirmation = E('div', { 'class': 'as-feedback as-feedback-info', hidden: true }, [confirmationText, confirmationBody, E('div', { 'class': 'as-buttons' }, [confirm, cancel])]);
  var previous = button('上一页', function() { if (previous.disabled) return; page--; signature = ''; return refreshList(); });
  var next = button('下一页', function() { if (next.disabled) return; page++; signature = ''; return refreshList(); });
  var pager=E('div',{'class':'as-buttons as-sms-pages',hidden:true},[previous,next]);
  var refresh = button('刷新短信', refreshList, 'as-text-button');
  var tools=E('div',{'class':'as-buttons as-sms-tools'},[grouping,unread,refresh]);
  var close = button('收起全文', function() { selected = ''; full.hidden = true; fullBody.textContent = ''; }, 'as-text-button');
  full.appendChild(E('div', { 'class': 'as-buttons' }, [copy, close]));
  var root = E('section', { 'class': 'as-card as-sms', 'aria-label': '短信' }, [
   E('div', { 'class': 'as-card-heading' }, [E('h3', {}, '短信'), count]),
   warning,
   search, tools, listHint, list, pager, full,
   E('div', { 'class': 'as-sms-compose' }, [
    E('h4', {}, '新短信'), E('label', { 'for': 'as-sms-number', 'class': 'as-field-label' }, '收件号码'), number,replyHint,detach,backToNew,rebind,
    E('label', { 'for': 'as-sms-text', 'class': 'as-field-label' }, '短信内容'), body, counter,
    E('p', { id: 'as-sms-help', 'class': 'as-caption' }, '最多 1000 字，超过 70 字自动分段，可能按多条计费。暂不支持 emoji。'),
    E('div', { 'class': 'as-buttons' }, [send]), confirmation, feedback, ack,
    E('details',{'class':'as-details'},[E('summary',{},'短信通知与隐私'),phoneStatus,pushState,privacy])
   ])
  ]);
  update(); refreshList(); checkJob(); refreshPhoneStatus();
  function pollMessages() {
   return Promise.all([checkJob(), Date.now() - lastPhoneStatus >= 10000 ? refreshPhoneStatus() : Promise.resolve(), Date.now() - lastList >= 10000 ? refreshList() : Promise.resolve()]);
  }
  poll.add(pollMessages, 2);
  if(split){var compose=root.querySelector('.as-sms-compose');compose.querySelector('h4').remove();compose.classList.add('as-compose-separated');return {inbox:root,compose:E('section',{'class':'as-card as-sms'},[E('h3',{},'发短信'),compose])};}
  return root;
 }
});
