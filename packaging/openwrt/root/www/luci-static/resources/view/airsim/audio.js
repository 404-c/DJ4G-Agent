'use strict';
'require view';
'require view.airsim.ui as ui';
'require view.airsim.extensions as extensions';
'require view.airsim.kernel as kernel';
return view.extend({load:function(){return kernel.load();},render:function(data){
 var p=extensions.render('audio');
 var info=ui.card('内核',[E('p',{'class':'as-copy'},'当前内核：'+((data&&data.kernel)||'未知')),
  E('p',{'class':'as-caption'},'本部署不支持在线切换内核，升级请走刷机流程；这里只读展示。')]);
 return ui.page('audio','音频、自检、内核。','组件是否匹配、系统缺少什么。',p.cards.concat([info]),null,p.feedback);
},handleSaveApply:null,handleSave:null,handleReset:null});
