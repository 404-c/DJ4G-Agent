// Synthetic audio only. No microphone, device, network or sound output.
import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
const root=new URL('../packaging/openwrt/root/www/luci-static/resources/view/airsim/',import.meta.url);
const processor=readFileSync(new URL('webphone_pcm.js',root),'utf8');
function make(rate) {
 let C,frames=[];
 class Worklet { constructor(){this.port={postMessage:b=>frames.push(b)}} }
 new Function('AudioWorkletProcessor','sampleRate','registerProcessor',processor)(Worklet,rate,(name,k)=>{assert.equal(name,'airsim-phone-pcm');C=k});
 const node=new C();
 return {node,frames,feed:b=>node.port.onmessage({data:b}),render:x=>{const out=new Float32Array(x.length);assert.ok(node.process([[x]],[[out]]));return out;}};
}
function signal(rate,freq,seconds) {
 const f=make(rate);
 f.feed({type:'capture',enabled:true});
 for(let i=0;i<rate*seconds;i+=128){
  const x=Float32Array.from({length:Math.min(128,rate*seconds-i)},(_,k)=>.45*Math.sin((i+k)*2*Math.PI*freq/rate));
  f.render(x);
 }
 assert.equal(f.frames.length,seconds*50);
 let sum=0,n=0;
 for(const data of f.frames.slice(1)){
  assert.equal(data.byteLength,320);const v=new DataView(data);
  for(let i=0;i<160;i++){sum+=(v.getInt16(i*2,true)/32768)**2;n++;}
 }
 return Math.sqrt(sum/n);
}
for(const rate of [44100,48000,96000]) {
 test('PCM microphone keeps phase, packet length and rejects aliasing at '+rate,()=>{
  const rms=signal(rate,700,3);
  const db=20*Math.log10(rms/(.45/Math.SQRT2));
  assert.ok(Math.abs(db+4)<.1,'microphone trim '+db+' dB');
  assert.ok(signal(rate,6100,2)<.005);
 });
 test('playback interpolates, bounds stale frames and does not transmit before answer at '+rate,()=>{
  const f=make(rate);
  const b=new ArrayBuffer(320),v=new DataView(b);
  for(let i=0;i<160;i++)v.setInt16(2*i,Math.round(12000*Math.sin(i*Math.PI/4)),true);
  f.feed(b);
  assert.ok(f.render(new Float32Array(128)).every(x=>x===0));
  for(let j=0;j<35;j++)f.feed(b);
  assert.ok(f.node.w-f.node.r<=1120);
  const out=f.render(new Float32Array(128));
  assert.ok(out.every(Number.isFinite)&&out.some(x=>x>.25)&&out.some(x=>x<-.25));
  assert.equal(f.frames.length,0);
  f.feed({type:'capture',enabled:true});
  f.render(new Float32Array(rate/50).fill(.25));
  assert.equal(f.frames.length,1);
  f.feed({type:'capture',enabled:false});
  f.render(new Float32Array(rate/25).fill(.25));
  assert.equal(f.frames.length,1);
 });
}

test('mic peak control uses the packet already in hand and recovers without a gain jump',()=>{
 const f=make(48000);
 const peak=buf=>{
  const pcm=new DataView(buf);
  return Math.max(...Array.from({length:160},(_,i)=>Math.abs(pcm.getInt16(i*2,true))));
 };
 for(const at of [0,1,7,39,40,87,159]) {
  f.feed({type:'capture',enabled:true});
  const n=f.frames.length;
  f.node.mic.fill(.3);
  f.node.mic[at]=at%2?-1.2:1.2;
  f.node.sendMicFrame();
  assert.equal(f.frames.length,n+1);
  assert.equal(peak(f.frames.at(-1)),16384);
  const limited=f.node.micGain;
  f.node.mic.fill(.3);
  f.node.sendMicFrame();
  assert.ok(f.node.micGain>limited && f.node.micGain<=limited+.010001);
  for(let k=0;k<30;k++)f.node.sendMicFrame();
  assert.ok(Math.abs(f.node.micGain-10**(-4/20))<1e-6);
 }
});
test('quiet audio is preserved and capture restart resets gain and partial samples',()=>{
 const f=make(48000);
 f.feed({type:'capture',enabled:true});
 f.render(new Float32Array(1400).fill(1));
 assert.ok(f.node.micGain<.55);
 f.feed({type:'capture',enabled:false});
 f.feed({type:'capture',enabled:true});
 f.render(new Float32Array(960).fill(.001));
 assert.equal(f.frames.length,2);
 const v=new DataView(f.frames[1]);
 assert.equal(v.getInt16(318,true),21);
 for(let i=0;i<160;i++)assert.ok(Math.abs(v.getInt16(i*2,true))<24);
});
test('microphone gain control is off, echo cancellation and noise suppression remain on',()=>{
 const web=readFileSync(new URL('webphone.js',root),'utf8');
 assert.match(web,/autoGainControl:\s*false/);
 assert.match(web,/echoCancellation:\s*true/);
 assert.match(web,/noiseSuppression:\s*true/);
});

test('web mic uses the selected gain once and limits hot input at every level',()=>{
 const f=make(48000);
 for(const gainDB of [...Array.from({length:16},(_,i)=>i-5),-6,11,1.5,'5',null,undefined]){
  const db=Number.isInteger(gainDB)&&gainDB>=-5&&gainDB<=10?gainDB:-4;
  f.feed({type:'capture',enabled:true,gainDB});
  f.node.mic.fill(.0625);f.node.sendMicFrame();
  const value=new DataView(f.frames.pop()).getInt16(0,true);
  assert.equal(value,Math.round(2048*10**(db/20)));
  f.node.mic.fill(-1);f.node.sendMicFrame();
  const frame=new Int16Array(f.frames.pop());
  assert.ok(frame.every(n=>n<0&&n>=-16384));
 }
});

test('playback refills adapt to bursts, shrink on stable input and reset on reconnect',()=>{
 const f=make(48000), packet=new ArrayBuffer(320), silent=new Float32Array(960);
 for(let n=0;n<6;n++){
  for(let i=0;i<5;i++)f.feed(packet);
  for(let i=0;i<8;i++)f.render(silent);
 }
 assert.equal(f.node.target,640);
 assert.ok(f.node.underruns>=4);
 for(let i=0;i<1700;i++){f.feed(packet);f.render(silent)}
 assert.equal(f.node.target,320);
 assert.equal(f.frames.length,0);
 f.feed({type:'capture',enabled:false,flush:true});
 assert.equal(f.node.w-f.node.r,0);
 assert.equal(f.node.play,false);
});
