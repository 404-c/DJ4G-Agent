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
 assert.deepEqual(t.sends()[0].args,['15550001111','测试 fixture']);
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
 const t=await setup(undefined,{total:1,pages:1,msgs:[{id:'b'.repeat(32),dir:'mt',peer:'10086',preview:'fixture'}]});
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
