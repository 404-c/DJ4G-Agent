// AudioWorklet module, loaded directly by audioWorklet.addModule().
// Preserve phase and filter history across Web Audio render quanta. Both
// directions use the hardware sample rate, including Safari at 44.1 kHz.
class AirSIMPhonePCM extends AudioWorkletProcessor {
 constructor() {
  super();
  this.capture=false;
  this.rate=sampleRate;
  this.ratio=this.rate/8000;
  this.phase=0;
  this.src=new Float32Array(512);
  this.head=0;
  this.out=new DataView(new ArrayBuffer(320));
  this.fill=0;
  this.up=this.coefficients(Math.min(255,Math.ceil(this.ratio*7)*2+1),.43/this.ratio);
  this.down=this.coefficients(21,.46);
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
    if(this.w-this.r>1120) this.r=this.w-480;
   } else if(data && data.type==='capture') {
    this.capture=data.enabled===true;
    this.fill=0;this.phase=0;this.src.fill(0);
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
 process(inputs,outputs) {
  const input=inputs[0][0],output=outputs[0][0];
  if(!this.play && this.w-this.r>=320) this.play=true;
  // A small clock correction keeps independent USB and browser clocks in step.
  const step=8000/this.rate*(1+Math.max(-.003,Math.min(.003,(this.w-this.r-320)*.00001)));
  for(let i=0;i<output.length;i++) {
   if(this.capture) {
    this.src[this.head++ & 511]=input?input[i]:0;
    this.phase+=8000;
    if(this.phase>=this.rate) {
     this.phase-=this.rate;
     const h=this.up[Math.floor(this.phase*64/8000)];
     let value=0;
     for(let j=0;j<h.length;j++)value+=this.src[(this.head-1-j)&511]*h[j];
     this.out.setInt16(2*this.fill++,Math.max(-32768,Math.min(32767,Math.round(value*32768))),true);
     if(this.fill===160) {
      const b=this.out.buffer;this.port.postMessage(b,[b]);
      this.out=new DataView(new ArrayBuffer(320));this.fill=0;
     }
    }
   }
   if(this.play && this.w-this.r<12)this.play=false;
   if(this.play) {
    const pos=Math.floor(this.r),h=this.down[Math.floor((this.r-pos)*64)];
    let value=0;
    for(let j=0;j<h.length;j++)value+=this.queue[(pos-10+j)&2047]*h[j];
    output[i]=this.last=value;
    this.r+=step;
   } else {this.last*=.96;output[i]=this.last;}
  }
  return true;
 }
}
registerProcessor('airsim-phone-pcm',AirSIMPhonePCM);
