// Synthetic fixtures only. Never submits SMS to a device.
import {test} from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
const source=readFileSync(new URL('../packaging/openwrt/root/www/luci-static/resources/view/airsim/sms.js',import.meta.url),'utf8');
const flush=async()=>{for(let i=0;i<12;i++)await Promise.resolve()};
async function setup(phoneReply, customList) {
 const elements=[],requests=[];let poll;
 const replies={sms_status:async()=>phoneReply||({available:true,source:'native',state:'ready',last_success_at:1}),sms_list:async()=>customList||({total:1,unread:1,page:1,pages:1,msgs:[{id:'000001',dir:'mt',status:'unread',peer:'fixture',preview:'<script>fixture</script>'}]}),sms_show:async()=>({ok:1,text:'id: 000001\n---\n<script>full fixture</script>'}),sms_job:async()=>({none:1}),sms_send:async()=>({ok:1,started:1})};
 function E(tag,attrs={},children=[]) {
  const node={tag,attrs,children:[],value:attrs.value??'',disabled:false,hidden:!!attrs.hidden,className:attrs.class??'',focus(){},appendChild(c){this.children.push(c)},replaceChildren(...c){this.children=c}};
  let content='';Object.defineProperty(node,'textContent',{get(){return content||this.children.map(x=>typeof x==='string'?x:x.textContent).join('')},set(v){content=String(v);this.children=[]}});
  if(Array.isArray(children))node.children=children;else node.textContent=children;
  elements.push(node);return node;
 }
 const module=new Function('baseclass','rpc','poll','E',source)({extend:x=>x},{declare:spec=>(...args)=>{requests.push({method:spec.method,args});return replies[spec.method](...args)}},{add:fn=>{poll=fn}},E);
 const root=module.render();await flush();
 const byId=id=>elements.find(e=>e.attrs.id===id);
 const button=label=>elements.find(e=>e.tag==='button'&&e.textContent===label);
 const number=byId('as-sms-number'),body=byId('as-sms-text');
 return {root,elements,requests,replies,number,body,button,poll:()=>poll(),compose(n='15550001111',text='测试 fixture'){number.value=n;body.value=text;body.attrs.input()},sends:()=>requests.filter(r=>r.method==='sms_send')};
}
test('only listing and job status load automatically; content remains plain text',async()=>{
 const t=await setup();assert.deepEqual(t.requests.map(r=>r.method),['sms_list','sms_job','sms_status']);
 assert.ok(t.root.textContent.includes('<script>fixture</script>'));
 assert.equal(t.elements.some(e=>e.tag==='script'||'innerHTML' in e),false);
 await t.button('查看全文 · 标记已读').attrs.click();
 assert.deepEqual(t.requests.find(r=>r.method==='sms_show').args,['000001']);
 assert.ok(t.root.textContent.includes('<script>full fixture</script>'));
});
test('confirmation required; double click is fenced and queued is not delivered',async()=>{
 const t=await setup();t.compose();t.button('发送短信').attrs.click();assert.equal(t.sends().length,0);
 let finish;t.replies.sms_send=()=>new Promise(resolve=>finish=resolve);
 const first=t.button('确认发送').attrs.click();await t.button('确认发送').attrs.click();assert.equal(t.sends().length,1);
 assert.deepEqual(t.sends()[0].args,['15550001111','测试 fixture','','',false]);
 finish({ok:1,started:1});await first;
 assert.ok(t.root.textContent.includes('正在等待基带确认'));assert.equal(t.button('发送短信').disabled,true);
 t.replies.sms_job=async()=>({done:1,ok:1});await t.poll();
 assert.ok(t.root.textContent.includes('不代表对方已收到'));assert.equal(t.body.value,'测试 fixture');
 assert.equal(t.sends().length,1);
});
test('long SMS text is allowed and marked for concatenation',async()=>{
 const t=await setup();t.compose('15550001111','长短信'.repeat(30));
 assert.equal(t.button('发送短信').disabled,false);
 assert.ok(t.root.textContent.includes('长短信分条'));
});
test('invalid recipients, oversized text, controls and emoji cannot submit',async()=>{
 const t=await setup();
 for(const [n,b] of [['12;sh','x'],['15550001111','x'.repeat(1001)],['15550001111','🙂'],['15550001111','\x01'],['15550001111','  ']]){
  t.compose(n,b);assert.equal(t.button('发送短信').disabled,true);t.button('发送短信').attrs.click();await t.button('确认发送').attrs.click();
 }
 assert.equal(t.sends().length,0);
});
test('unknown submission never retries automatically and requires acknowledgment',async()=>{
 const t=await setup();t.compose();t.replies.sms_send=async()=>{throw Error('timeout')};
 t.button('发送短信').attrs.click();await t.button('确认发送').attrs.click();
 await t.poll();await t.poll();assert.equal(t.sends().length,1);assert.equal(t.button('发送短信').disabled,true);
 assert.equal(t.body.value,'测试 fixture');t.button('已核对结果，继续编辑').attrs.click();assert.equal(t.button('发送短信').disabled,false);
});
test('existing native job locks send, polling preserves draft',async()=>{
 const t=await setup();t.compose();t.replies.sms_job=async()=>({running:1,elapsed:5});await t.poll();
 assert.equal(t.button('发送短信').disabled,true);assert.equal(t.body.value,'测试 fixture');assert.equal(t.sends().length,0);
 t.replies.sms_job=async()=>({done:1,ok:0,error:'fixture'});await t.poll();assert.equal(t.button('发送短信').disabled,true);
});
test('missing native service fails closed and does not disturb other view modules',async()=>{
 const t=await setup();t.compose();t.replies.sms_job=async()=>{throw Error('no ubus object')};await t.poll();
 assert.equal(t.button('发送短信').disabled,true);assert.equal(t.sends().length,0);
});
test('cancelling confirmation returns unchanged draft without sending',async()=>{
 const t=await setup();t.compose();t.button('发送短信').attrs.click();t.button('返回编辑').attrs.click();
 assert.equal(t.body.value,'测试 fixture');assert.equal(t.number.disabled,false);assert.equal(t.sends().length,0);
});

// A readable LuCI inbox must not hide a broken phone/Agent inbox.
test('phone SMS diagnostic distinguishes native, compatibility, waiting and failure',async()=>{
 for (const [reply,text] of [
  [{available:true,source:'native',state:'ready'},'手机短信源可读（原生短信池）'],
  [{available:true,source:'compat',state:'ready'},'手机短信源可读（兼容快照）'],
  [{available:true,source:'native_json',state:'ready'},'原生 JSON 收件库（SIM 1）'],
  [{available:true,source:'compat',state:'error'},'手机短信链路异常'],
  [{available:true,source:'unavailable',state:'waiting'},'等待首次有效读取'],
  [{available:false},'无法查询']
 ]) {
  const t=await setup(reply);
  assert.ok(t.root.textContent.includes(text));
  assert.ok(t.root.textContent.includes('<script>fixture</script>'));
  assert.equal(t.sends().length,0);
 }
});
test('phone status permission is read-only and arbitrary error text is not rendered',async()=>{
 const acl=JSON.parse(readFileSync(new URL('../packaging/openwrt/root/usr/share/rpcd/acl.d/luci-app-airsim.json',import.meta.url),'utf8'))['luci-app-airsim'];
 assert.ok(acl.read.ubus.airsim.includes('sms_status'));
 assert.ok(!acl.write.ubus.airsim.includes('sms_status'));
 const t=await setup({available:true,source:'<script>private</script>',state:'error',last_poll_error:'secret fixture'});
 assert.ok(!t.root.textContent.includes('secret fixture'));
 assert.ok(!t.root.textContent.includes('<script>private</script>'));
});

test('integrated synchronous SMS requires an explicit receipt and never resends',async()=>{
 for (const [receipt,hint,locked] of [
  [{ok:true,sent:true,segments:1},'已确认提交 1 段',false],
  [{sent:false,uncertain:true,segments:2},'请勿整条重发',true],
  [{sent:false,uncertain:true,segments:0},'未获确认',true],
  [{ok:true},'未获确认',true],
  [{sent:false,uncertain:false,segments:0},'未提交',false]
 ]) {
 const t=await setup(); t.compose('10086','fixture'); t.replies.sms_send=async()=>receipt;
 t.button('发送短信').attrs.click();await t.button('确认发送').attrs.click();await t.poll();await t.poll();
 assert.ok(t.root.textContent.includes(hint));assert.equal(t.sends().length,1);
 assert.equal(t.body.value,receipt.sent?'':'fixture');assert.equal(t.body.disabled,locked);
 }
});

test('clear uses the full count and revision, reports a stale confirmation, never retries',async()=>{
 const list={total:23,unread:0,page:1,pages:2,revision:'b'.repeat(32),msgs:[{id:'c'.repeat(32),dir:'mi',peer:'fixture',preview:'test'}]};
 const t=await setup(null,list);
 let prompt='';
 const old=globalThis.window;
 try {
  globalThis.window={confirm(text){prompt=text;return true;}};
  const clear=t.button('清空全部短信');
  t.replies.sms_delete_all=async()=>({error:'列表有变化'});
  await clear.attrs.click();
  await clear.attrs.click();
  const calls=t.requests.filter(x=>x.method==='sms_delete_all');
  assert.match(prompt,/共 23 条/);
  assert.equal(calls.length,1);
  assert.deepEqual(calls[0].args,[list.revision]);
  assert.match(t.root.textContent,/未确认清空/);
 } finally {if(old===undefined)delete globalThis.window;else globalThis.window=old;}
});
test('old inbox without a snapshot cannot be cleared accidentally',async()=>{
 const t=await setup();
 assert.equal(t.button('清空全部短信'),undefined);
});
test('reply fills a short-code recipient but requires an explicit send and confirmation',async()=>{
 const t=await setup(undefined,{total:1,pages:1,current_line:'lineA',msgs:[{id:'b'.repeat(32),line:'lineA',dir:'mt',peer:'10086',preview:'fixture'}]});
 t.button('回复').attrs.click();
 assert.equal(t.number.value,'10086');assert.equal(t.body.value,'');assert.equal(t.sends().length,0);
 t.body.value='fixture';t.body.attrs.input();t.button('发送短信').attrs.click();
 assert.equal(t.sends().length,0);assert.equal(t.button('确认发送').disabled,false);
 t.button('返回编辑').attrs.click();assert.equal(t.sends().length,0);
 const other=await setup();assert.equal(other.button('回复').hidden,true);
});

test('offer copy only for a single unambiguous code in an opened message', async () => {
 for (const [body, visible] of [['验证码 123456',true],['OTP: 1234',true],['订单 123456',false],['订单 123456 验证码 3456',false],['验证码 123456789',false]]) {
  const t=await setup();
  assert.equal(t.button('复制验证码').hidden,true);
  t.replies.sms_show=async()=>({ok:1,text:'id: 000001\n---\n'+body});
  await t.button('查看全文 · 标记已读').attrs.click();
  assert.equal(t.button('复制验证码').hidden,!visible);
  await t.button('收起全文').attrs.click();
  assert.equal(t.sends().length,0);
 }
});
test('scanned history, handset sync and cleanup have independent receipts',async()=>{
 const t=await setup(undefined,{total:1,unread:0,page:1,pages:1,issue:'key',mode:'off',msgs:[{id:'000002',peer:'fixture',dir:'mi',cleanup:'deferred',synced:true,notification:'history'}]});
 for(const label of ['模块清理待复核','手机已确认保存','历史补收 · 不推送','短信密钥缺失'])assert.ok(t.root.textContent.includes(label),label);
});

const boundList = (line = 'sim-A') => ({
 total:1,pages:1,current_line:'sim-A',msgs:[{id:'a'.repeat(32),peer:'10086',preview:'test',dir:'mi',line}]
});
test('replies stay bound across refresh and refused sends keep the draft',async()=>{
 const list=boundList(),t=await setup(undefined,list);
 t.button('回复').attrs.click();
 assert.ok(t.number.disabled);
 t.body.value='reply';t.body.attrs.input();t.button('发送短信').attrs.click();
 list.current_line='sim-B';await t.poll();
 t.replies.sms_send=async()=>({sent:false,uncertain:false,segments:0,line_changed:true});
 await t.button('确认发送').attrs.click();
 assert.deepEqual(t.sends()[0].args,['10086','reply','a'.repeat(32),'sim-A',false]);
 assert.match(t.root.textContent,/SIM 卡已变化/);
 assert.equal(t.body.value,'reply');
 t.button('发送短信').attrs.click();await t.button('确认发送').attrs.click();
 assert.equal(t.sends().length,1);
 const saved=globalThis.window;
 try {
  globalThis.window={confirm:()=>true};t.button('改为新短信').attrs.click();
  assert.equal(t.number.disabled,false);assert.equal(t.body.value,'reply');
 } finally {if(saved===undefined)delete globalThis.window;else globalThis.window=saved}
});
test('wrong SIM, no SIM and legacy records cannot silently select a different SIM',async()=>{
 for (const current of ['sim-B','']) {
  const t=await setup(undefined,{...boundList(),current_line:current});
  t.button('回复').attrs.click();assert.equal(t.number.value,'');assert.equal(t.sends().length,0);
  assert.match(t.root.textContent,/换回原卡|无法确认当前 SIM/);
 }
 const t=await setup(undefined,boundList('unbound'));
 t.button('回复').attrs.click();t.body.value='fixture';t.body.attrs.input();
 const saved=globalThis.window;
 try {
  globalThis.window={confirm:()=>false};t.button('发送短信').attrs.click();
  await t.button('确认发送').attrs.click();assert.equal(t.sends().length,0);
  globalThis.window.confirm=()=>true;t.button('发送短信').attrs.click();
  await t.button('确认发送').attrs.click();
  assert.deepEqual(t.sends()[0].args,['10086','fixture','a'.repeat(32),'sim-A',true]);
 } finally {if(saved===undefined)delete globalThis.window;else globalThis.window=saved}
});
test('notification detail uses allowlisted receipts and retry times, never raw errors',async()=>{
 for(const [receipt,state,hint] of [['pushed','accepted','APNs 已接受'],['unknown','accepted','推送结果未知'],['duplicate','accepted','未重复推送'],['apns_failed','pending','苹果推送失败'],['rate_limit','pending','中继限流'],['private-error','failed','通知重试已结束']]){
  const list=boundList();
  Object.assign(list.msgs[0],{receipt,notification:state,attempts:3,last_ms:1200,next_ms:3200});
  const t=await setup(undefined,list);
  assert.ok(t.root.textContent.includes(hint));assert.match(t.root.textContent,/已重试 2 次/);
  assert.equal(t.root.textContent.includes('下次重试'),state==='pending');
  assert.equal(t.root.textContent.includes('private-error'),false);
 }
});
test('thread navigation preserves SIM scope only inside that conversation', async()=>{
 const list=boundList(),t=await setup(undefined,list);
 await t.button('按号码分组').attrs.click();
 await t.button('查看会话').attrs.click();
 const query=()=>t.requests.filter(r=>r.method==='sms_list').at(-1).args;
 assert.deepEqual(query(),['1','','10086',false,false,'sim-A']);
 await t.button('返回会话').attrs.click();
 assert.deepEqual(query(),['1','','',true,false,'']);
});

test('SMS labels show the carrier and warn only when SIM identity differs or cannot be verified', async()=>{
 const card='dj4g-example-7b2f';
 for(const [current,line,carrier,expected] of [
  [card,card,'中国移动','中国移动'],
  [card,card,'',''],
  ['another',card,'中国移动','中国移动 · 非当前卡'],
  ['another',card,'','非当前卡'],
  ['',card,'中国移动','中国移动 · 待核对'],
  [card,'unbound','','原卡未知']
 ]){
  const list=boundList(line);
  list.current_line=current;
  Object.assign(list.msgs[0],{carrier,time:'2026-01-02T12:34:56Z',cleanup:'released',count:2,unread:1});
  const t=await setup(undefined,list);
  const caption=()=>t.elements.filter(e=>e.tag==='article').at(-1).children[1].textContent;
  assert.equal(caption(),['2026-01-02 12:34',expected,'模块已清理'].filter(Boolean).join(' · '));
  await t.button('按号码分组').attrs.click();
  assert.equal(caption(),' · '+[expected,'2 条','1 未读'].filter(Boolean).join(' · '));
  assert.equal(t.sends().length,0);
 }
});

test('reply and confirmation hide opaque SIM labels while retaining the bound account', async()=>{
 for(const carrier of ['中国移动','']){
  const card='dj4g-example-7b2f',list=boundList(card);
  list.current_line=card;
  list.msgs[0].carrier=carrier;
  const t=await setup(undefined,list);
  t.button('回复').attrs.click();
  assert.ok(t.elements.some(e=>e.tag==='p' && e.textContent===(carrier?'回复原短信 · 中国移动':'回复原短信')));
  t.body.value='fixture';t.body.attrs.input();t.button('发送短信').attrs.click();
  assert.doesNotMatch(t.root.textContent,/7b2f|设备内标识|发送卡 /i);
  assert.match(t.root.textContent,/可能产生短信费用/);
  await t.button('确认发送').attrs.click();
  assert.deepEqual(t.sends()[0].args,['10086','fixture','a'.repeat(32),card,false]);
 }
});

test('refresh detects a SIM swap even if both cards have the same visible suffix',async()=>{
 const list=boundList('dj4g-a-7b2f');
 list.current_line=list.msgs[0].line;
 list.msgs[0].carrier='中国移动';
 const t=await setup(undefined,list);
 assert.doesNotMatch(t.root.textContent,/非当前卡/);
 list.current_line='dj4g-b-7b2f';
 await t.button('刷新短信').attrs.click();
 assert.match(t.root.textContent,/中国移动 · 非当前卡/);
 t.elements.filter(e=>e.tag==='button'&&e.textContent==='回复').at(-1).attrs.click();
 assert.match(t.root.textContent,/换回原卡/);
 assert.equal(t.number.value,'');
 assert.equal(t.sends().length,0);
});

test('reply drafts are isolated from new messages and other peers',async()=>{
 const t=await setup(null,{current_line:'alpha',msgs:[{peer:'10001',id:'000001',line:'alpha',dir:'mt'},{peer:'10002',id:'000002',line:'alpha',dir:'mt'}]});
 const reply=t.elements.filter(x=>x.tag==='button'&&x.textContent==='回复');
 t.compose('10003','new draft');
 reply[0].attrs.click();assert.equal(t.body.value,'');t.body.value='reply one';
 reply[1].attrs.click();assert.equal(t.body.value,'');t.body.value='reply two';
 reply[0].attrs.click();assert.equal(t.body.value,'reply one');assert.equal(t.number.value,'10001');
 t.button('返回新短信').attrs.click();assert.equal(t.body.value,'new draft');assert.equal(t.number.value,'10003');
 reply[1].attrs.click();assert.equal(t.body.value,'reply two');assert.equal(t.sends().length,0);
});

test('same number on two SIMs never shares a reply, including a swap at confirmation',async()=>{
 const list=boundList(),t=await setup(undefined,list);
 const reply=()=>t.elements.filter(e=>e.tag==='button'&&e.textContent==='回复').at(-1).attrs.click();
 async function swap(line){
  list.current_line=line;list.msgs[0].line=line;
  await t.button('刷新短信').attrs.click();
 }
 reply();t.body.value='private A';t.body.attrs.input();
 t.button('发送短信').attrs.click();
 await swap('sim-B');await t.button('确认发送').attrs.click();
 assert.equal(t.sends().length,0);assert.equal(t.body.value,'private A');
 reply();assert.equal(t.body.value,'');t.body.value='private B';t.body.attrs.input();
 await swap('sim-A');reply();assert.equal(t.body.value,'private A');
 assert.equal(t.sends().length,0);
});

test('clear follows refresh outside the inbox scroll area and disappears with filters',async()=>{
 const t=await setup(null,{total:1,revision:'f'.repeat(32),msgs:[{id:'123',peer:'fixture'}]});
 const tools=t.elements.find(e=>e.className.includes('as-sms-tools'));
 const list=t.elements.find(e=>e.className.includes('as-sms-list'));
 assert.deepEqual(tools.children.map(n=>n.textContent),['按号码分组','只看未读','刷新短信','清空全部短信']);
 assert.ok(!list.textContent.includes('清空全部短信'));
 const clear=t.button('清空全部短信');
 await t.button('只看未读').attrs.click();
 assert.ok(!tools.textContent.includes('清空全部短信'));
 await clear.attrs.click();
 assert.ok(!t.requests.some(x=>x.method==='sms_delete_all'));
});
