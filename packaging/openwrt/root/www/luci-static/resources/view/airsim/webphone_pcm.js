// AudioWorklet module, loaded directly by audioWorklet.addModule().
// Preserve phase and filter history across Web Audio render quanta. Both
// directions use the hardware sample rate, including Safari at 44.1 kHz.
// The browser owns its microphone gain. The QDC507 bridge applies only
// downlink gain to this path. Keep the pre-update trim for old gateways.
const defaultMicDB=-4;
const micCeiling=.5;
class AirSIMPhonePCM extends AudioWorkletProcessor {
 constructor() {
  super();
  this.capture=false;
  this.rate=sampleRate;
  this.ratio=this.rate/8000;
  this.phase=0;
  this.src=new Float32Array(512);
  this.head=0;
  this.mic=new Float32Array(160);
  this.nominal=Math.pow(10,defaultMicDB/20);
  this.micGain=this.nominal;
  this.fill=0;
  this.up=this.coefficients(Math.min(255,Math.ceil(this.ratio*7)*2+1),.43/this.ratio);
  this.down=this.coefficients(21,.46);
  // 40 ms for a stable link, up to 80 ms only after short refills.
  this.target=320;this.stable=0;this.fade=0;this.underruns=0;this.trims=0;
  this.queue=new Float32Array(2048);
  this.w=0;
  this.r=0;
  this.play=false;
  this.last=0;
  this.port.onmessage=({data})=>{
   if(data instanceof ArrayBuffer && data.byteLength===320) {
    const pcm=new DataView(data);
    for(let i=0;i<160;i++) this.queue[this.w++ & 2047]=pcm.getInt16(2*i,true)/32768;
    // Discard very late playback instead of allowing latency to grow.
    if(this.w-this.r>1120) {
     this.r=this.w-Math.max(480,this.target);
     this.fade=64;this.origin=this.last;this.trims++;
    }
    if(this.play&&++this.stable>=400){
     this.target=Math.max(320,this.target-80);this.stable=0;
    }
   } else if(data && data.type==='capture') {
    if(data.flush){this.r=this.w=0;this.queue.fill(0);this.play=false;this.last=0;this.target=320;this.stable=0;this.fade=0;}
    this.capture=data.enabled===true;
    const db=data.gainDB;
    this.nominal=Math.pow(10,(Number.isInteger(db)&&db>=-5&&db<=10?db:defaultMicDB)/20);
    this.fill=0;this.phase=0;this.src.fill(0);this.micGain=this.nominal;
   }
  };
 }
 coefficients(n,cut) {
  const phases=[];
  for(let p=0;p<64;p++) {
   const h=new Float32Array(n);
   let sum=0;
   for(let i=0;i<n;i++) {
    const x=i-(n-1)/2-p/64, a=2*Math.PI*i/(n-1);
    const win=.42-.5*Math.cos(a)+.08*Math.cos(2*a);
    h[i]=win*(x===0?2*cut:Math.sin(2*Math.PI*cut*x)/(Math.PI*x));
    sum+=h[i];
   }
   for(let i=0;i<n;i++)h[i]/=sum;
   phases.push(h);
  }
  return phases;
 }
 sendMicFrame() {
  // Use the 20 ms packet already needed for transport as look-ahead.
  // Ramp down before a hot transient, then recover slowly across packets.
  // No per-sample hard clipping, silence gate or extra frame of latency.
  const start=this.micGain;
  let peak=0,attack=40;
  for(let i=0;i<160;i++) {
   const level=Math.abs(this.mic[i]);
   if(level*start>micCeiling)attack=Math.min(attack,i+1);
   peak=Math.max(peak,level);
  }
  const end=Math.min(this.nominal,start+.01,peak>0?micCeiling/peak:this.nominal);
  const ramp=end<start?attack:160;
  const pcm=new DataView(new ArrayBuffer(320));
  for(let i=0;i<160;i++) {
   const gain=start+(end-start)*Math.min(1,(i+1)/ramp);
   pcm.setInt16(i*2,Math.round(this.mic[i]*gain*32768),true);
  }
  this.micGain=end;
  this.fill=0;
  this.port.postMessage(pcm.buffer,[pcm.buffer]);
 }
 process(inputs,outputs) {
  const input=inputs[0][0],output=outputs[0][0];
  if(!this.play && this.w-this.r>=this.target) {
   this.play=true;this.fade=64;this.origin=this.last;
  }
  // A small clock correction keeps independent USB and browser clocks in step.
  const step=8000/this.rate*(1+Math.max(-.003,Math.min(.003,(this.w-this.r-this.target)*.00001)));
  for(let i=0;i<output.length;i++) {
   if(this.capture) {
    this.src[this.head++ & 511]=input?input[i]:0;
    this.phase+=8000;
    if(this.phase>=this.rate) {
     this.phase-=this.rate;
     const h=this.up[Math.floor(this.phase*64/8000)];
     let value=0;
     for(let j=0;j<h.length;j++)value+=this.src[(this.head-1-j)&511]*h[j];
     this.mic[this.fill++]=Number.isFinite(value)?value:0;
     if(this.fill===160)this.sendMicFrame();
    }
   }
   if(this.play && this.w-this.r<12) {
    this.play=false;this.stable=0;this.underruns++;
    this.target=Math.min(640,this.target+80);
   }
   if(this.play) {
    const pos=Math.floor(this.r),h=this.down[Math.floor((this.r-pos)*64)];
    let value=0;
    for(let j=0;j<h.length;j++)value+=this.queue[(pos-10+j)&2047]*h[j];
    if(this.fade>0) {const f=this.fade--/64;value=this.origin*f+value*(1-f);}
    output[i]=this.last=value;
    this.r+=step;
   } else {this.last*=.96;output[i]=this.last;}
  }
  return true;
 }
}
registerProcessor('airsim-phone-pcm',AirSIMPhonePCM);
