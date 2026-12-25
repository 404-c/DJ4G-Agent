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
  assert.ok(rms>.29&&rms<.34);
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
