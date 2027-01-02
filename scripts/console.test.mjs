import {test} from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
const web=new URL('../packaging/openwrt/root/www/luci-static/resources/view/airsim/',import.meta.url);
const tick=()=>new Promise(r=>setImmediate(r));
function harness(){
 const requests=[],polls=[],nodes=[];let confirmation=false;
 const states={pcm_gain:{ok:true,settings:{downlink_gain_db:3,uplink_gain_db:0,web_uplink_gain_db:-4}},network:{ok:true,supported:false,reason:'unknown layout',mode:'cell',admin_known:false},bluetooth:{ok:true,supported:false,reason:'no controller'},notifications:{ok:true,provider:'webhook'},maintenance_job:{ok:true,none:true},flow_status:{ok:true,supported:false},selfcheck:{ok:true,checks:[]},audio_catalog:{ok:true,profiles:[{kernel:'7.3',id:'unknown',installable:false,evidence:'unverified'}]}};
 function E(tag,attrs={},children=[]){
  const n={tag,attrs,children:[],value:attrs.value||'',checked:!!attrs.checked,disabled:!!attrs.disabled,hidden:!!attrs.hidden,style:{},parentNode:null,
   get className(){return this.attrs.class||'';},set className(v){this.attrs.class=v;},
   get firstChild(){return this.children[0];},
   appendChild(child){if(child&&typeof child==='object'){child.remove();child.parentNode=this;}this.children.push(child);return child;},
   insertBefore(child,before){this.appendChild(child);this.children.pop();this.children.splice(Math.max(0,this.children.indexOf(before)),0,child);},
   remove(){if(this.parentNode){this.parentNode.children=this.parentNode.children.filter(c=>c!==this);this.parentNode=null;}},
   replaceChildren(...children){this.children.forEach(c=>{if(c&&typeof c==='object')c.parentNode=null;});this.children=[];children.forEach(c=>this.appendChild(c));},
   setAttribute(k,v){this.attrs[k]=String(v);},getAttribute(k){return this.attrs[k];},addEventListener(k,v){this.attrs[k]=v;},focus(){},
   querySelector(sel){return walk(this).find(c=>c!==this&&(sel.startsWith('.')?c.className.split(' ').includes(sel.slice(1)):c.tag===sel));},
   querySelectorAll(sel){return walk(this).filter(c=>c!==this&&(sel.startsWith('.')?c.className.split(' ').includes(sel.slice(1)):c.tag===sel));}
  };
  n.classList={add(...classes){n.className=[...new Set(n.className.split(' ').concat(classes))].join(' ');}};
  Object.defineProperty(n,'textContent',{get(){return n.children.map(c=>typeof c==='object'?c.textContent:c).join('');},set(v){n.replaceChildren(String(v));}});
  (Array.isArray(children)?children:[children]).forEach(c=>n.appendChild(c));nodes.push(n);return n;
 }
 function walk(n){return [n,...n.children.filter(c=>c&&typeof c==='object').flatMap(walk)];}
 const document={documentElement:E('html'),querySelectorAll:()=>[]};
 const storage=new Map(),localStorage={getItem:k=>storage.get(k)||null,setItem:(k,v)=>storage.set(k,v)};
 const status={running:false,service_alive:false,calls:{available:true,calls:[]},agent:{reachable:false},version:'test'};
 const replies={settings_get:{ok:true,version:'test',settings:{mode:'cloud',interface:'br-lan',pair_port:8580,control_port:8581,pcm_port:8582}},status,updates_status:{ok:true,policy:{automatic:true,previews:false},cache:{},busy:false},kernel_status:{ok:true,kernel:'5.4',choices:[],bundles:[],audio:[]},sms_list:{ok:true,msgs:[],total:0,pages:1},sms_job:{none:1},pair_clients:{ok:true,clients:[]}};
 const cache={baseclass:{extend:x=>x},view:{extend:x=>x},poll:{add:f=>polls.push(f),remove:f=>{const i=polls.indexOf(f);if(i>=0)polls.splice(i,1);}},rpc:{declare:spec=>(...args)=>{
  const req={method:spec.method,args};requests.push(req);
  if(spec.method==='device_read')return Promise.resolve(states[JSON.parse(args[0]).action]);
  if(spec.method==='device_write')return typeof replies.device_write==='function'?replies.device_write():Promise.resolve(replies.device_write||{ok:true,pending:true,id:'job',message:'pending'});
  return Promise.resolve(replies[spec.method]||{ok:false});
 }}};
 function load(name){if(cache[name])return cache[name];const code=readFileSync(new URL(name.replace('view.airsim.','')+'.js',web),'utf8'),names=[],values=[];
  for(const m of code.matchAll(/'require ([a-zA-Z0-9_.]+)(?: as ([a-zA-Z0-9_]+))?';/g)){names.push(m[2]||m[1]);values.push(load(m[1]));}
  return cache[name]=new Function('E','L','window','localStorage','document',...names,code)(E,{resource:x=>x,url:x=>'/cgi-bin/luci/'+x},{confirm:()=>confirmation,addEventListener(){},removeEventListener(){},location:{origin:'http://router.invalid',protocol:'http:'}},localStorage,document,...values);
 }
 return {load,requests,states,replies,nodes,polls,walk,confirm:v=>confirmation=v};
}
const readACL=JSON.parse(readFileSync(new URL('../packaging/openwrt/root/usr/share/rpcd/acl.d/luci-app-airsim.json',import.meta.url),'utf8'))['luci-app-airsim'].read.ubus;
const readRPCs=new Set([].concat(readACL.airsim||[],readACL.mu300dash||[]));
test('shared controllers cannot auto-mount as competing LuCI views',()=>{
 for(const name of ['extensions','manage','kernel','overview_panel']){
  const code=readFileSync(new URL(name+'.js',web),'utf8');
  assert.match(code,/'require baseclass';/);assert.doesNotMatch(code,/'require view';|return view\.extend/);
 }
});
test('menu pages expose matching views and stay on read-only RPCs',async()=>{
 const menu=JSON.parse(readFileSync(new URL('../packaging/openwrt/root/usr/share/luci/menu.d/luci-app-airsim.json',import.meta.url),'utf8'));
 const views=Object.entries(menu).filter(([,v])=>v.action&&v.action.type==='view').map(([k,v])=>[k.split('/').at(-1),v.action.path.replace(/^airsim\//,'')]);
 assert.deepEqual(views.map(v=>v[0]),['overview','messages','connect','clients','maintenance']);
 for(const [route,view] of views){
  const h=harness(),page=h.load('view.airsim.'+view);
  const root=page.render(page.load?await page.load():undefined);await tick();
  assert.equal(root.attrs['data-page'],route);
  if(route==='maintenance'){
   const link=h.walk(root).find(n=>n.tag==='a'&&n.textContent==='打开项目 Release');
   assert.equal(link.href??link.attrs.href,'https://github.com/404-c/DJ4G-Agent/releases');
  }
  // 导航由 LuCI 自己的 menu.d 标签栏负责，面板内不再重复画一条。
  assert.equal(h.walk(root).filter(n=>n.tag==='a'&&n.className.includes('as-menu-item')).length,0,route+' renders duplicate nav');
  assert.ok(h.requests.every(r=>readRPCs.has(r.method)),route+' issued non-read RPC: '+h.requests.map(r=>r.method).join(','));
 }
});
test('overview groups the original controls without relying on translated titles or moving nested sections',async()=>{
 const h=harness(),panel=h.load('view.airsim.overview_panel_4'),render=panel.render;
 let status,dial,nested;
 panel.render=function(...args){
  const root=render.apply(this,args);
  status=root.querySelector('.as-status');
  status.querySelector('h3').textContent='Device status';
  dial=root.querySelector('.as-dial');
  nested=h.load('view.airsim.ui').card('通话音量',[]);
  dial.appendChild(nested);
  return root;
 };
 const page=h.load('view.airsim.overview_12'),root=page.render(await page.load());
 const layout=root.querySelector('.as-overview-layout');
 const [left,right]=layout.children;
 assert.equal(layout.children.length,2);
 assert.equal(left.className,'as-col');
 assert.equal(right.className,'as-col');
 assert.equal(left.children.length,3);
 assert.equal(left.children[1],root.querySelector('.as-pair'));
 assert.equal(left.children[2],dial);
 assert.equal(nested.parentNode,dial);
 assert.equal(right.children.length,2);
 assert.equal(right.children[0],status);
 assert.equal(right.children[1],root.querySelector('.as-gain-card'));
 assert.equal(right.children[1].querySelectorAll('.as-gain-row').length,3);
 assert.equal(layout.style.display,undefined);
 page.unload();
});

test('network switch confirms once and reflects only confirmed state; unknown firewall stays disabled',async()=>{
 const h=harness();h.states.network={ok:true,supported:true,mode:'cell',admin_known:false};
 const root=h.load('view.airsim.net').render();await tick();const controls=h.walk(root).filter(n=>n.attrs.role==='switch');const net=controls.find(n=>n.attrs['aria-label']==='Wi-Fi 上网'),admin=controls.find(n=>n.attrs['aria-label']==='允许从 Wi-Fi 打开');
 assert.equal(admin.disabled,true);net.checked=true;await net.attrs.change();assert.equal(net.checked,false);assert.equal(h.requests.filter(r=>r.method==='device_write').length,0);
 h.confirm(true);net.checked=true;await net.attrs.change();assert.equal(net.checked,false);assert.equal(net.disabled,true);await net.attrs.change();assert.equal(h.requests.filter(r=>r.method==='device_write').length,1);
 h.states.network.mode='wifi';h.states.maintenance_job={ok:true,job:{id:'job',done:true,result:{ok:true}}};for(const f of h.polls)await f();
 assert.equal(net.checked,true);assert.equal(net.disabled,false);assert.equal(h.requests.filter(r=>r.method==='device_write').length,1);
});

async function gainHarness(){
 const h=harness(),module=h.load('view.airsim.pcm_gain');
 const root=module.render(await module.load());
 return Object.assign(h,{root,button:name=>h.walk(root).find(n=>n.tag==='button'&&n.textContent===name),field:key=>h.walk(root).find(n=>n.attrs.id==='as-pcm-'+key+'_gain_db')});
}
test('settings exposes device volume separately from browser appearance; opening only reads',async()=>{
 const h=harness(),page=h.load('view.airsim.settings'),root=page.render(await page.load());
 assert.ok(h.walk(root).some(n=>n.tag==='h3'&&n.textContent==='通话音量'));
 assert.ok(root.textContent.includes('通话音量保存到设备'));
 assert.equal(h.walk(root).find(n=>n.tag==='a'&&n.textContent==='项目源码与发布').attrs.href,'https://github.com/404-c/DJ4G-Agent');
 assert.equal(h.requests.filter(r=>r.method==='device_write').length,0);
 assert.equal(h.walk(root).find(n=>n.attrs.id==='as-pcm-downlink_gain_db').value,'3');
});
test('volume sends all three settings once; reset edits draft without writing',async()=>{
 const h=await gainHarness();
 h.button('恢复原音量').attrs.click();assert.equal(h.field('downlink').value,'0');
 assert.equal(h.requests.filter(r=>r.method==='device_write').length,0);
 h.field('downlink').value='6';
 let finish;h.replies.device_write=()=>new Promise(r=>finish=r);
 const save=h.button('保存音量').attrs.click();
 await h.button('保存音量').attrs.click();assert.equal(h.button('保存音量').disabled,true);
 const writes=h.requests.filter(r=>r.method==='device_write');assert.equal(writes.length,1);
 const payload=JSON.parse(writes[0].args[0]);assert.equal(payload.action,'pcm_gain_save');assert.equal(payload.confirm,true);
 assert.deepEqual(JSON.parse(payload.payload),{downlink_gain_db:6,uplink_gain_db:0,web_uplink_gain_db:0});
 finish({ok:true,settings:{downlink_gain_db:6,uplink_gain_db:0,web_uplink_gain_db:0},message:'saved'});await save;
 assert.ok(h.root.textContent.includes('已保存'));
 assert.equal(h.button('保存音量').disabled,true);
});
test('volume draft survives status polling; saving locks when settings are unknown',async()=>{
 const h=await gainHarness();
 assert.equal(h.button('保存音量').disabled,true);
 h.field('downlink').value='5';h.field('downlink').attrs.input();
 // 运行中、未知、已停止：轮询只刷新状态，不改草稿，也不把保存按钮锁死。
 for(const state of [{running:true,service_alive:true,audio:{downlink_gain_db:3,uplink_gain_db:0,web_uplink_gain_db:-4}},{},{running:false,service_alive:false}]){
  h.replies.status=state;for(const poll of h.polls)await poll();
  assert.equal(h.field('downlink').value,'5');
  assert.equal(h.button('保存音量').disabled,false);
 }
 assert.equal(h.requests.filter(r=>r.method==='device_write').length,0);
 // 读取失败 → 设置未知，禁止保存，且草稿仍在。
 h.states.pcm_gain={ok:false,error:'offline'};await h.button('重新读取').attrs.click();
 assert.equal(h.button('保存音量').disabled,true);
 assert.equal(h.field('downlink').value,'5');
});
test('volume read failure never defaults over settings; uncertain save requires explicit reread',async()=>{
 const h=await gainHarness();h.field('downlink').value='6';h.field('downlink').attrs.input();h.replies.device_write={ok:false,error:'failed'};
 await h.button('保存音量').attrs.click();assert.equal(h.button('保存音量').disabled,true);assert.equal(h.field('downlink').value,'6');
 for(const poll of h.polls)await poll();assert.equal(h.button('保存音量').disabled,true);
 h.states.pcm_gain={ok:false,error:'offline'};await h.button('重新读取').attrs.click();assert.equal(h.button('保存音量').disabled,true);assert.equal(h.field('downlink').value,'6');
 h.states.pcm_gain={ok:true,settings:{downlink_gain_db:3,uplink_gain_db:0,web_uplink_gain_db:-4}};await h.button('重新读取').attrs.click();
 assert.equal(h.field('downlink').value,'3');assert.equal(h.button('保存音量').disabled,true);
 assert.equal(h.field('downlink').disabled,false);
 assert.equal(h.requests.filter(r=>r.method==='device_write').length,1);
});

// A pure LuCI harness: no real calls, microphones, accounts or messages.
async function incomingHarness(){
 const h=harness();
 const page=h.load('view.airsim.overview_12');
 const root=page.render(await page.load());
 const card=root.querySelector('.as-webphone');
 card.isConnected=true;
 const dialog=()=>root.querySelector('dialog');
 const actions=()=>h.requests.filter(r=>r.method==='call_action');
 const ring=(id,state='incoming',number='5550100')=>({id:'mu300-'+id,state,number,direction:'incoming'});
 async function status(calls,available=true){
  h.replies.status={running:true,agent:{reachable:true},webphone_origin:'https://router.invalid:8443',audio_available:true,calls:{available,calls}};
  await h.polls[0]();
 }
 return {h,root,card,dialog,actions,ring,status,close:()=>page.unload()};
}
test('the overview opens one dialog per incoming call and never auto-answers or reads SMS',async()=>{
 const {h,root,card,dialog,actions,ring,status,close}=await incomingHarness();
 try{
  assert.equal(card.attrs.id,'as-overview-phone');
  assert.doesNotMatch(root.textContent,/页面外观|收发短信|发短信|打开电话与短信/);
  assert.equal(root.querySelector('.as-sms'),undefined);
  assert.match(root.textContent,/通话音量/);
  assert.ok(!dialog());
  await status([ring('test')]);
  const first=dialog();
  assert.equal(first.attrs.role,'alertdialog');
  assert.ok(first.textContent.includes('5550100'));
  assert.ok(first.querySelector('.as-wp-accept').hidden); // HTTP cannot silently answer.
  assert.equal(first.querySelector('a').attrs.rel,'noreferrer');
  assert.ok(first.querySelector('a').href.startsWith('https://router.invalid:8443/cgi-bin/luci/'));
  await status([ring('test','waiting')]);
  assert.equal(dialog(),first);
  first.querySelector('.as-wp-collapse').attrs.click();
  await status([ring('test')]);
  assert.ok(!dialog());
  assert.equal(root.querySelector('.as-wp-inline-peer').textContent,'5550100');
  await status([ring('next','incoming','')]);
  assert.ok(dialog().textContent.includes('号码隐藏'));
  first.querySelector('.as-wp-reject').attrs.click();
  assert.ok(dialog());
  assert.equal(actions().length,0);
  await status([ring('next','active')]);
  assert.ok(!dialog());
  assert.equal(h.requests.filter(r=>r.method.startsWith('sms_')).length,0);
 }finally{close();}
});
test('an ended, ambiguous, stale, or outgoing call must not leave an actionable incoming popup',async()=>{
 const {h,card,dialog,actions,ring,status,close}=await incomingHarness();
 try{
  await status([ring('a')]);
  const old=dialog();
  await status([]);
  assert.ok(!dialog());
  await status([{...ring('b','ringing'),direction:'outgoing'}]);
  assert.ok(!dialog());
  await status([ring('a'),ring('b','waiting')]);
  assert.ok(!dialog());
  await status([ring('c')],false);
  assert.ok(!dialog());
  await status([ring('c')]);
  assert.ok(dialog());
  old.querySelector('.as-wp-reject').attrs.click();
  assert.equal(actions().length,0);
  const end=h.walk(card).find(n=>n.tag==='button'&&n.textContent==='挂断');
  end.click=()=>end.attrs.click();
  h.replies.call_action={ok:true};
  const live=dialog();
  live.querySelector('.as-wp-reject').attrs.click();
  live.querySelector('.as-wp-reject').attrs.click();
  await tick();
  assert.deepEqual(actions().map(a=>a.args),[['hangup','','mu300-c','']]);
  assert.ok(!dialog());
  await status([]);
  await status([ring('c')]);
  assert.ok(dialog());
  assert.equal(card.querySelector('.as-feedback').hidden,true);
 }finally{close();}
 assert.ok(!dialog());
});

test('volume sliders show signed levels, save independently and check all returned settings',async()=>{
 const h=await gainHarness();
 for(const key of ['downlink','uplink','web_uplink']){
  const {min,max,step}=h.field(key).attrs;
  assert.deepEqual([min,max,step],['-5','10','1']);
 }
 h.field('uplink').value='-5';h.field('uplink').attrs.input();
 h.field('web_uplink').value='10';h.field('web_uplink').attrs.input();
 assert.ok(h.root.textContent.includes('-5 dB')&&h.root.textContent.includes('+10 dB'));
 assert.ok(!h.root.textContent.includes('+-'));
 h.replies.device_write={ok:true,settings:{downlink_gain_db:3,uplink_gain_db:-5,web_uplink_gain_db:-4}};
 await h.button('保存音量').attrs.click();
 const writes=h.requests.filter(r=>r.method==='device_write');
 assert.equal(writes.length,1);
 assert.deepEqual(JSON.parse(JSON.parse(writes[0].args[0]).payload),{downlink_gain_db:3,uplink_gain_db:-5,web_uplink_gain_db:10});
 assert.ok(h.button('保存音量').disabled);
 await h.button('重新读取').attrs.click();
 assert.equal(h.field('web_uplink').value,'-4');
});

test('stepping, bounds, individual reset and restoring saved values do not trigger writes',async()=>{
 const h=await gainHarness();
 const rows=h.walk(h.root).filter(n=>n.className==='as-gain-row');
 assert.equal(rows.length,3);
 const btn=(i,text)=>h.walk(rows[i]).find(n=>n.tag==='button'&&n.textContent===text);
 assert.ok(h.button('保存音量').disabled);
 btn(2,'−').attrs.click();
 assert.equal(h.field('web_uplink').value,'-5');
 assert.ok(btn(2,'−').disabled);
 btn(1,'+').attrs.click();
 assert.ok(h.root.textContent.includes('有 2 项尚未保存'));
 btn(1,'0').attrs.click();btn(2,'+').attrs.click();
 assert.ok(btn(1,'0').disabled);
 assert.equal(h.field('web_uplink').value,'-4');
 assert.equal(h.field('downlink').value,'3');
 assert.ok(h.button('保存音量').disabled);
 assert.ok(!h.root.textContent.includes('尚未保存'));
 for(let i=0;i<7;i++)btn(0,'+').attrs.click();
 assert.ok(btn(0,'+').disabled);
 assert.equal(h.field('downlink').value,'10');
 h.field('downlink').value='3';h.field('downlink').attrs.input();
 for(const poll of h.polls)await poll();
 await h.button('保存音量').attrs.click();
 assert.ok(h.button('保存音量').disabled);
 assert.equal(h.requests.filter(r=>r.method==='device_write').length,0);
});

test('local call history links listed masters only and clears by explicit revision',async()=>{
 const h=harness(), f='2026-01-01/call-110000-out.wav';
 h.replies.call_history={ok:true,revision:'a'.repeat(32),rows:[
  {number:'fixture',direction:'incoming',missed:true,recordings:['gone.wav']},
  {number:'fixture',direction:'outgoing',connected:true,duration_sec:76,recordings:[f]}]};
 h.replies.recordings_list={ok:true,files:[{name:f}]};
 h.replies.call_history_clear={result:'stale'};
 const page=h.load('view.airsim.messages_v51').render();await tick();
 const find=label=>h.walk(page).find(n=>n.textContent===label);
 assert.ok(find('fixture · 呼出 · 1 分 16 秒'));
 assert.equal(h.walk(page).filter(n=>n.tag==='summary'&&n.textContent==='查看录音').length,1);
 find('只看未接').attrs.click();
 assert.ok(find('fixture · 呼入 · 未接'));assert.ok(!find('查看录音'));
 assert.ok(find('清空通话记录').attrs.disabled);
 find('显示全部').attrs.click();
 const writes=()=>h.requests.filter(r=>r.method==='call_history_clear');
 await find('清空通话记录').attrs.click();assert.equal(writes().length,0);
 h.confirm(true);await find('清空通话记录').attrs.click();
 assert.deepEqual(writes().map(r=>r.args),[['a'.repeat(32)]]);
 assert.ok(find('记录已变化，未清空。请重新核对。'));
 assert.ok(!h.requests.some(r=>r.method.startsWith('recordings_delete')));
});

test('call report separates grouped microphone arrivals and quiet reserve from real losses',async()=>{
 const h=harness();
 const q={up:1600,down:1600,up_gaps:240,down_gaps:0,drops:0,fills:0,gap_ms:167,queue_ms:140,up_quiet_ms:200,down_quiet_ms:100,raw_rails:0,up_rails:0,sent_rails:0,spikes:0,write_errors:0,segments:1};
 h.replies.call_history={ok:true,rows:[q,{...q,reserve:3,rounded:24,raw_rails:30,drops:1,matched_quiet:10,aec_fallbacks:5}].map((quality,i)=>({number:'fixture'+i,direction:'outgoing',connected:true,duration_sec:32,recordings:[],quality}))};
 h.replies.recordings_list={ok:true,files:[]};
 const page=h.load('view.airsim.messages_v51').render();await tick();
 const summaries=h.walk(page).filter(n=>n.tag==='summary').map(n=>n.textContent);
 assert.ok(summaries.includes('通话质量报告'));
 assert.ok(summaries.includes('模块输入触顶 · 有丢帧或补帧'));
 assert.ok(page.textContent.includes('静音预留 3 帧'));
 assert.ok(page.textContent.includes('已修整削波采样 24'));
 assert.ok(page.textContent.includes('已补过的迟到静音 10 帧 · 非静音丢帧 0 帧 · 回声保护 5 帧'));
 assert.ok(!page.textContent.includes('undefined'));
});

test('single timeline joins exact paths once and keeps older recordings searchable',async()=>{
 const h=harness(), f='2027-01-01/call-100000-in-5550101',old='2026-12-31/call-100000-in-5550101';
 h.replies.call_history={ok:true,revision:'h',rows:[
  {id:'one',number:'5550101',direction:'incoming',connected:true,started_at:'2027-01-01T10:00:00Z',recordings:[f+'.wav',f+'.wav']},
  {id:'two',number:'5550101',direction:'incoming',missed:true,recordings:['missing.wav']}]};
 h.replies.recordings_list={ok:true,revision:'rev1',files:[f+'.wav',f+'-local.wav',old+'.wav'].map(name=>({name,size:16044}))};
 const page=h.load('view.airsim.messages_v51').render();await tick();
 const find=label=>h.walk(page).find(n=>n.textContent===label), log=page.querySelector('.as-unified-log');
 assert.equal(page.querySelectorAll('.as-log-card').length,1);
 assert.equal(log.querySelectorAll('article').length,3);
 assert.equal(log.querySelectorAll('summary').length,2);
 assert.ok(log.textContent.includes('仅录音'));
 find('只看录音').attrs.click();assert.equal(log.querySelectorAll('article').length,2);
 find('管理').attrs.click();find('全选本页').attrs.click();
 assert.ok(find('删除选中录音（2）'));assert.ok(find('清空全部录音').disabled);
 const search=log.querySelector('input');search.value='2026-12-31';search.attrs.input();
 assert.equal(log.querySelectorAll('article').length,1);assert.ok(find('删除选中录音').disabled);
 find('全选本页').attrs.click();h.confirm(true);
 h.replies.recordings_delete={ok:true,revision:'rev2',removed:1};
 await find('删除选中录音（1）').attrs.click();
 assert.deepEqual(h.requests.filter(x=>x.method==='recordings_delete').map(x=>x.args),[[old+'.wav','rev1']]);
 assert.ok(!h.requests.some(x=>x.method==='call_history_clear'||x.method==='recordings_delete_all'));
});

test('a failed list does not hide the other source, and busy recordings cannot be removed',async()=>{
 const h=harness();
 h.replies.recordings_list={ok:true,busy:true,revision:'rev',files:[{name:'call-100000-in-5550101.wav'}]};
 const page=h.load('view.airsim.messages_v51').render();await tick();
 const find=label=>h.walk(page).find(n=>n.textContent===label);
 assert.ok(find('查看录音'));assert.match(page.textContent,/通话记录读取失败/);
 find('管理').attrs.click();assert.ok(find('清空全部录音').disabled);assert.ok(find('全选本页').disabled);
 h.replies.call_history={ok:true,rows:[{number:'5550102',direction:'outgoing',connected:true}]};
 h.replies.recordings_list={ok:false};
 await find('刷新记录').attrs.click();
 assert.ok(find('5550102'));assert.match(page.textContent,/录音读取失败/);
});
