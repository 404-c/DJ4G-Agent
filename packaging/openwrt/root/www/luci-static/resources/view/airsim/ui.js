'use strict';
'require baseclass';
'require view.airsim.appearance as appearance';
// DJ4G presentation adapter. Layout reference and attribution: docs/UI_ADAPTATION.md.
// 只列出本机真正可用的页面（connect/net/call 需要尚未接入的设备管理后端）。
var pages=[['overview','设备概览'],['connect','连接'],['clients','客户端'],['messages','短信'],['recordings','录音'],['maintenance','维护'],['settings','外观与设置'],['bluetooth','蓝牙'],['audio','音频']];
// 页面导航交给 LuCI 自己的标签栏（menu.d），面板内不再重复画一条，
// 避免两套导航不同步、点进不存在的路由。
function menu(current) { return E('span', { 'class': 'as-menu-anchor' }); }
function card(title,children){return E('section',{'class':'as-card as-console-card'},[E('h3',{},title)].concat(children));}
function page(id,title,description,cards,meta,feedback){
 var label=(pages.find(function(p){return p[0]===id;})||['','AirSIM'])[1];
 return appearance.apply(E('div',{'class':'as-root as-console','data-page':id},[
  E('link',{rel:'stylesheet',href:L.resource('view/airsim/overview.css')}),E('link',{rel:'stylesheet',href:L.resource('view/airsim/console.css')}),menu(id),
  E('header',{'class':'as-header'},[E('div',{},[E('div',{'class':'as-eyebrow'},'AirSIM · '+label),E('h2',{},title),E('p',{},description)]),meta||E('span',{'class':'as-version'},'DJ4G')]),
  feedback||E('span'),E('div',{'class':'as-layout'},cards),E('footer',{'class':'as-footer'},'AirSIM for DJ4G · '+label)
 ]));
}
function decorate(root,id){
 root.classList.add('as-console');root.setAttribute('data-page',id);
 root.insertBefore(menu(id),root.firstChild);
 root.appendChild(E('link',{rel:'stylesheet',href:L.resource('view/airsim/console.css')}));
 return appearance.apply(root);
}
return baseclass.extend({page:page,card:card,menu:menu,decorate:decorate,pages:pages});
