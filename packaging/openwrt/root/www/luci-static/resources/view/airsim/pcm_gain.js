'use strict';
'require baseclass';
'require rpc';
'require poll';
'require view.airsim.ui as ui';
'require view.airsim.device as device';

var getStatus=rpc.declare({object:'airsim',method:'status',expect:{},reject:true});
var keys=['downlink_gain_db','uplink_gain_db','web_uplink_gain_db'];
var minDB=-5, maxDB=10;
function valid(s){return s&&keys.every(function(k){return Number.isInteger(s[k])&&s[k]>=minDB&&s[k]<=maxDB;});}
function level(n){return (n>0?'+':'')+n+' dB';}
function position(n){return 100*(n-minDB)/(maxDB-minDB);}
return baseclass.extend({
 load:function(){return Promise.all([device.read('pcm_gain').catch(function(e){return {error:e.message};}),getStatus().catch(function(){return {};})]);},
 render:function(data){
  var state=data&&data[1]||{},saved=null,pending=false,uncertain=false,rows={};
  var feedback=E('p',{'class':'as-caption as-gain-note',role:'status','aria-live':'polite'});
  var runtime=E('p',{'class':'as-caption as-gain-runtime'});
  function locked(){return pending||!saved||uncertain;}
  function value(k){return Number(rows[k].field.value);}
  function changes(){return saved?keys.filter(function(k){return value(k)!==saved[k];}).length:0;}
  function refreshControls(){
   var disabled=locked();
   keys.forEach(function(k){
    var row=rows[k],n=value(k);
    row.field.disabled=disabled;
    row.minus.disabled=disabled||n<=minDB;
    row.plus.disabled=disabled||n>=maxDB;
    row.zero.disabled=disabled||n===0;
   });
   save.disabled=disabled||changes()===0;
   reset.disabled=disabled||keys.every(function(k){return value(k)===0;});
   reload.disabled=pending;
   runtime.textContent=state.audio&&state.audio.active?'通话中，保存后下一通生效。':'保存后下一通生效，无需重启。';
  }
  function update(k){
   var row=rows[k],n=value(k),text=level(n);
   row.output.textContent=text;
   row.field.setAttribute('aria-valuetext',text);
   row.fill.style.left=position(Math.min(n,0))+'%';
   row.fill.style.width=Math.abs(position(n)-position(0))+'%';
  }
  function paintValues(s){keys.forEach(function(k){rows[k].field.value=String(s[k]);update(k);});}
  function draft(){
   var count=changes();
   feedback.textContent=count?'有 '+count+' 项尚未保存':'已保存';
   refreshControls();
  }
  function accept(r){
   saved=r&&r.ok&&valid(r.settings)?r.settings:null;
   if(saved){paintValues(saved);uncertain=false;feedback.textContent='已保存';}
   else feedback.textContent=r&&r.error||'无法读取音量设置，请重新读取。';
  }
  function slider(k,label){
   var id='as-pcm-'+k,row=rows[k]={};
   function edit(n){
    if(locked())return;
    row.field.value=String(Math.min(maxDB,Math.max(minDB,n)));
    update(k);draft();
   }
   function button(text,hint,by){
    return E('button',{type:'button','class':by?'as-gain-step':'as-gain-zero','aria-label':label+hint,
     title:hint,click:function(){edit(by?value(k)+by:0);}},text);
   }
   row.output=E('output',{'for':id},'—');
   row.fill=E('span',{'class':'as-gain-fill'});
   row.minus=button('−','降低 1 dB',-1);
   row.plus=button('+','提高 1 dB',1);
   row.zero=button('0','恢复到 0 dB',0);
   row.field=E('input',{id:id,type:'range',min:String(minDB),max:String(maxDB),step:'1',value:'0',
    'aria-label':label,input:function(){if(!locked()){update(k);draft();}}});
   var zeroPos=position(0)+'%';
   row.zero.style.left=zeroPos;
   return E('div',{'class':'as-gain-row'},[
    E('div',{'class':'as-gain-heading'},[E('label',{'for':id},label),row.output]),
    E('div',{'class':'as-gain-control'},[
     row.minus,
     E('div',{'class':'as-gain-slider'},[
      E('div',{'class':'as-gain-rail','aria-hidden':'true'},[row.fill,E('span',{'class':'as-gain-mark',style:'left:'+zeroPos})]),
      row.field,
      E('div',{'class':'as-gain-scale'},[E('span',{},String(minDB)),row.zero,E('span',{},'+'+maxDB)])
     ]),
     row.plus
    ])
   ]);
  }
  async function read(){
   if(pending)return;
   pending=true;refreshControls();
   try{var result=await Promise.all([device.read('pcm_gain'),getStatus().catch(function(){return {};})]);state=result[1];accept(result[0]);}
   catch(e){saved=null;feedback.textContent=e.message||'读取失败，请重试。';}
   finally{pending=false;refreshControls();}
  }
  async function submit(){
   if(locked()||changes()===0)return;
   var next={};
   keys.forEach(function(k){next[k]=value(k);});
   if(!valid(next)){feedback.textContent='请选择 -5 到 +10 dB 的整数增益。';return;}
   pending=true;refreshControls();feedback.textContent='正在保存音量…';
   try{
    var r=await device.write('pcm_gain_save',{payload:JSON.stringify(next)});
    if(r.pending||!valid(r.settings)||keys.some(function(k){return r.settings[k]!==next[k];}))throw Error('未收到音量保存确认');
    accept(r);
   }catch(e){uncertain=true;feedback.textContent=(e.message||'保存结果未知')+'。请重新读取，不会自动重试。';}
   finally{pending=false;refreshControls();}
  }
  var down=slider(keys[0],'我听对方（共用下行）');
  var up=slider(keys[1],'对方听我（App 上行）');
  var web=slider(keys[2],'对方听我（网页上行）');
  var save=E('button',{type:'button','class':'as-button as-primary',click:submit},'保存音量');
  var reset=E('button',{type:'button','class':'as-button as-secondary',click:function(){
   if(reset.disabled)return;
   paintValues({downlink_gain_db:0,uplink_gain_db:0,web_uplink_gain_db:0});draft();
  }},'恢复原音量');
  var reload=E('button',{type:'button','class':'as-button as-secondary',click:read},'重新读取');
  accept(data&&data[0]);refreshControls();
  poll.add(function(){if(pending)return Promise.resolve();return getStatus().catch(function(){return {};}).then(function(s){if(!pending){state=s;refreshControls();}});},5);
  var card=ui.card('通话音量',[
   E('link',{rel:'stylesheet',href:L.resource('view/airsim/pcm_gain.css')}),
   E('p',{'class':'as-caption as-gain-help'},'拖动或点 − / + 微调 1 dB，点 0 单独复原。'),
   down,up,web,
   E('div',{'class':'as-gain-status'},[runtime,feedback]),
   E('div',{'class':'as-buttons as-gain-actions'},[save,reset,reload])
  ]);
  card.classList.add('as-gain-card');
  return card;
 }
});
