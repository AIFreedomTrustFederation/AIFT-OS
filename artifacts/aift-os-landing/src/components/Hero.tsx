import { motion } from "framer-motion";
import { useEffect, useRef } from "react";

// ALSS-001 candidate: nested ring tori, orthographic projection, symbolic colors.
function ToroidalCanvas() {
  const canvasRef = useRef<HTMLCanvasElement>(null);
  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    const gfx = canvas.getContext("2d");
    if (!gfx) return;
    const W = canvas.width, H = canvas.height;
    const tau = 2 * Math.PI;
    const R = 0.51;
    const palette = ["#000000","#800020","#991B1B","#D4AF37","#047857","#115E59","#1D4ED8","#581C87","#FFFFFF"];
    const color = (z: number, r: number) => palette[Math.max(0, Math.min(8, Math.round(4 * (1 + z / r))))];
    const point = (u: number, v: number, r: number) => {
      const x = (R + r * Math.cos(v)) * Math.cos(u);
      const y = (R + r * Math.cos(v)) * Math.sin(u);
      const z = r * Math.sin(v);
      return { x: W/2 + x * W*.47, y: H/2 + (y*.34-z*.94)*W*.47, z };
    };
    gfx.clearRect(0,0,W,H);
    for (const r of [0.18,0.26,0.34,0.42]) {
      gfx.globalAlpha = r === 0.42 ? 0.85 : 0.38;
      gfx.lineWidth = 1.2;
      for (let j=0;j<32;j++) {
        for (let k=0;k<96;k++) {
          const u=j*tau/32, v=k*tau/96;
          const a=point(u,v,r), b=point(u,v+tau/96,r);
          gfx.strokeStyle=color((a.z+b.z)/2,r);
          gfx.beginPath(); gfx.moveTo(a.x,a.y); gfx.lineTo(b.x,b.y); gfx.stroke();
        }
      }
      for (let j=0;j<16;j++) {
        const v=j*tau/16;
        gfx.strokeStyle=j===0 ? "#FFFFFF" : color(r*Math.sin(v),r);
        gfx.beginPath();
        for(let k=0;k<=96;k++){
          const p=point(k*tau/96,v,r);
          if(k===0) gfx.moveTo(p.x,p.y); else gfx.lineTo(p.x,p.y);
        }
        gfx.stroke();
      }
    }
    gfx.globalAlpha=1;
    // ALSS-002: dimensionless planar sacred geometry studies, not physical fields.
    const a = W * .052;
    gfx.save();
    gfx.translate(W/2,H/2);
    gfx.lineWidth = 1.3;
    gfx.strokeStyle = "#34D399";
    for(let q=-2;q<=2;q++) for(let s=-2;s<=2;s++){
      if(Math.abs(q+s)>2) continue;
      gfx.beginPath(); gfx.arc(a*(q+s/2),a*Math.sqrt(3)*s/2,a,0,tau); gfx.stroke();
    }
    // D12 rose mandala, r = A cos(6 theta).
    gfx.strokeStyle="#D4AF37";
    gfx.beginPath();
    for(let k=0;k<=720;k++){
      const t=k*tau/720, r=3.4*a*Math.cos(6*t);
      if(k===0) gfx.moveTo(r*Math.cos(t),r*Math.sin(t)); else gfx.lineTo(r*Math.cos(t),r*Math.sin(t));
    }
    gfx.closePath(); gfx.stroke();
    // Golden logarithmic spiral; not asserted equivalent to a Krystal spiral.
    const phi=(1+Math.sqrt(5))/2;
    for(let j=0;j<4;j++){
      gfx.strokeStyle=j%2===0?"#1D4ED8":"#991B1B";
      gfx.beginPath();
      for(let k=0;k<=360;k++){
        const t=k*2*tau/360, r=.075*a*Math.exp(2*Math.log(phi)*t/Math.PI), p=t+j*tau/4;
        if(k===0) gfx.moveTo(r*Math.cos(p),r*Math.sin(p)); else gfx.lineTo(r*Math.cos(p),r*Math.sin(p));
      }
      gfx.stroke();
    }
    // Bounded recursive triangular fractal: three half-scale copies.
    function gasket(x:number,y:number,size:number,depth:number){
      const h=size*Math.sqrt(3)/2;
      if(depth===0){
        gfx.beginPath(); gfx.moveTo(x,y); gfx.lineTo(x-size/2,y+h); gfx.lineTo(x+size/2,y+h); gfx.closePath(); gfx.stroke(); return;
      }
      gasket(x,y,size/2,depth-1);
      gasket(x-size/4,y+h/2,size/2,depth-1);
      gasket(x+size/4,y+h/2,size/2,depth-1);
    }
    gfx.strokeStyle="#581C87";
    gfx.globalAlpha=.65;
    gasket(0,-4.8*a,9.6*a,3);
    gfx.restore();
    const glow=gfx.createRadialGradient(W/2,H/2,0,W/2,H/2,W*.065);
    glow.addColorStop(0,"#FFFFFF"); glow.addColorStop(.3,"#34D399"); glow.addColorStop(1,"#04785700");
    gfx.fillStyle=glow; gfx.fillRect(W/2-W*.065,H/2-W*.065,W*.13,W*.13);
  }, []);
  return <canvas ref={canvasRef} width={700} height={700} role="img"
    aria-label="Conceptual nested ring tori with Flower of Life, rose mandala, golden spirals and triangular fractal; symbolic colors, not a measured physical field."
    className="w-full max-w-[700px] mx-auto opacity-90" style={{ maxHeight: "70vh", objectFit:"contain" }} />;
}


 // ALSS-003: bounded native GPU volume study; symbolic, not a physical simulation.
function LivingVolume() {
  const ref = useRef<HTMLCanvasElement>(null);
  useEffect(() => {
    const canvas = ref.current;
    if (!canvas) return;
    const gl = canvas.getContext("webgl2", { alpha: true, premultipliedAlpha: false });
    if (!gl) return;
    const vertex = `#version 300 es
    void main(){vec2 p=vec2(float((gl_VertexID<<1)&2),float(gl_VertexID&2));gl_Position=vec4(p*2.-1.,0.,1.);}`;
    const fragment = `#version 300 es
    precision highp float;
    uniform vec2 size;
    uniform float time;
    uniform vec2 angle;
    out vec4 outColor;
    float s(float x){x=clamp(x,0.,1.);return x*x*x*(10.+x*(-15.+6.*x));}
    // ALSS-007: seven symbolic lotus bands, not biological frequencies.
    vec3 linearRGB(vec3 c){return mix(c/12.92,pow((c+.055)/1.055,vec3(2.4)),step(vec3(.04045),c));}
    const int petals[7]=int[7](4,6,10,12,16,2,1000);
    const vec3 hues[7]=vec3[7](vec3(153.,27.,27.),vec3(128.,0.,32.),vec3(212.,175.,55.),vec3(4.,120.,87.),vec3(29.,78.,216.),vec3(88.,28.,135.),vec3(255.));
    vec3 palette(float h){
      float x=clamp((h+1.)*3.,0.,6.);
      int k=min(5,int(floor(x)));
      vec3 c=mix(linearRGB(hues[k]/255.),linearRGB(hues[k+1]/255.),s(fract(x)+float(x>=6.)));
      return c*s((h+1.)*6.);
    }
    float lotusField(float h,float u,float r){
      float sum=0.,weight=0.;
      for(int k=0;k<7;k++){
        float center=(float(k)-3.)/3.;
        float w=exp(-pow((h-center)*5.,2.));
        // Crown: 25 concentric rings of 40 petals = 1000 total in the canonical design.
        // This volume study resolves a 40-fold envelope, not all 1000 petals.
        float n=float(k==6?40:petals[k]);
        float target=.62+.18*cos(n*u);
        float d=r-target;
        sum+=w*exp(-d*d/.0018);weight+=w;
      }
      return sum/max(weight,1e-6);
    }
    mat2 rot(float a){return mat2(cos(a),sin(a),-sin(a),cos(a));}
    void main(){
      vec2 uv=(gl_FragCoord.xy-.5*size)/min(size.x,size.y)*2.3;
      vec3 accum=vec3(0.);float alpha=0.;
      for(int i=0;i<96;i++){
        vec3 p=vec3(uv,1.15-float(i)*2.3/95.);
        p.yz=rot(angle.x)*p.yz;p.xz=rot(angle.y)*p.xz;
        vec2 q=vec2(length(p.xy)-.60,p.z);
        float r=length(q)/.36;
        if(r>1.)continue;
        float h=clamp(p.z/.36,-1.,1.);
        float u=atan(p.y,p.x),v=atan(q.y,q.x+1e-8);
        float wave=.5+.5*(.6*r*cos(v+2.*u-time)+.4*r*r*cos(2.*v+3.*u-time));
        float bands=pow(.5+.5*cos(35.*r),12.);
        float winding=pow(.5+.5*cos(3.*v+5.*u-time),24.)*s(r)*r*r*r;
        // ALSS-004: exact planar constructions swept through toroidal coordinates.
        // Local cross-section coordinates; all curves sample the same spectral field.
        vec2 local=q/.36;
        float flower=10.;
        for(int j=-2;j<=2;j++)for(int k=-2;k<=2;k++){
          if(abs(j+k)>2)continue;
          vec2 center=.28*vec2(float(j)+.5*float(k),.866025403784*float(k));
          flower=min(flower,abs(length(local-center)-.28));
        }
        float rose=abs(r-.78*abs(cos(6.*v)))*s(r*20.)+(1.-s(r*20.));
        float lattice=max(exp(-flower*flower/ .00032),exp(-rose*rose/.00032));
        // Two regular tetrahedra, represented by their edge distances in model space.
        float tetra=10.;
        for(int signIndex=0;signIndex<2;signIndex++){
          float sg=signIndex==0?1.:-1.;
          vec3 vertices[4]=vec3[4](vec3(1.,1.,1.),vec3(1.,-1.,-1.),vec3(-1.,1.,-1.),vec3(-1.,-1.,1.));
          for(int j=0;j<4;j++)for(int k=j+1;k<4;k++){
            vec3 a=sg*.48*vertices[j],b=sg*.48*vertices[k],d=b-a;
            tetra=min(tetra,length(p-a-d*clamp(dot(p-a,d)/dot(d,d),0.,1.)));
          }
        }
        lattice=max(lattice,exp(-tetra*tetra/.00012));
        // Golden logarithmic spirals, quarter-turn growth = golden ratio.
        // Finite spiral arcs; angular copies and turns are evaluated explicitly.
        float spiral=10.;
        const float tau=6.28318530718;
        const float growth=.3063489625300331;
        for(int arm=0;arm<4;arm++){
          float a0=mod(v-float(arm)*tau/4.,tau);
          for(int turn=0;turn<2;turn++){
            float a1=a0+float(turn)*tau;
            float rr=.02*exp(growth*a1);
            spiral=min(spiral,abs(r-rr));
          }
        }
        float spiralField=exp(-spiral*spiral/.00018)*s(r*30.);
        // Three-level triangular gasket in barycentric coordinates.
        vec2 b=vec2((local.x+.8)/1.6-(local.y+.46)/2.771281292, (local.y+.46)/1.385640646);
        float gasket=0.;
        if(b.x>=0.&&b.y>=0.&&b.x+b.y<=1.){
          bool inside=true;
          for(int level=0;level<3;level++){
            if(b.x>=.5)b=2.*b-vec2(1.,0.);
            else if(b.y>=.5)b=2.*b-vec2(0.,1.);
            else if(b.x+b.y<=.5)b*=2.;
            else {inside=false;break;}
          }
          if(inside)gasket=1.-smoothstep(.015,.06,min(min(b.x,b.y),1.-b.x-b.y));
        }
        lattice=max(lattice,max(spiralField,gasket*.65));
        lattice=max(lattice,lotusField(h,u,r));
        float w=1.-(1.-exp(-r*r/.018))*(1.-s(pow(r,8.)));
        w*=s((h+1.)*4.);
        vec3 c=mix(palette(h),vec3(1.),w);
        c*=s((h+1.)*6.);
        c=mix(c,vec3(1.),.22*wave*winding*s((h+1.)*4.));
        float density=(.012+.045*bands+.06*winding+.025*lattice)*s((1.-r)*30.);
        accum+=(1.-alpha)*density*c;alpha+=(1.-alpha)*density;
      }
      vec3 c=accum/max(alpha,1e-6);
      c=mix(12.92*c,1.055*pow(max(c,vec3(0.)),vec3(1./2.4))-.055,step(vec3(.0031308),c));
      outColor=vec4(clamp(c,0.,1.),alpha);
    }`;
    const compile = (type: number, source: string) => {
      const shader = gl.createShader(type);
      if (!shader) return null;
      gl.shaderSource(shader, source); gl.compileShader(shader);
      if (!gl.getShaderParameter(shader, gl.COMPILE_STATUS)) { gl.deleteShader(shader); return null; }
      return shader;
    };
    const vs=compile(gl.VERTEX_SHADER,vertex),fs=compile(gl.FRAGMENT_SHADER,fragment);
    const program=gl.createProgram();
    if (!vs || !fs || !program) { if(vs)gl.deleteShader(vs);if(fs)gl.deleteShader(fs);if(program)gl.deleteProgram(program);return; }
    gl.attachShader(program,vs);gl.attachShader(program,fs);gl.linkProgram(program);
    gl.deleteShader(vs);gl.deleteShader(fs);
    if(!gl.getProgramParameter(program,gl.LINK_STATUS)){gl.deleteProgram(program);return;}
    gl.useProgram(program);
    const vao=gl.createVertexArray();gl.bindVertexArray(vao);
    const size=gl.getUniformLocation(program,"size"),time=gl.getUniformLocation(program,"time"),angle=gl.getUniformLocation(program,"angle");
    let frame=0, lastDraw=-Infinity, ax=.85,ay=0,drag=false,lastX=0,lastY=0,visible=true;
    let budget=240, slowFrames=0, fastFrames=0, dirty=true;
    const reduced=window.matchMedia("(prefers-reduced-motion: reduce)");
    const down=(e:PointerEvent)=>{drag=true;lastX=e.clientX;lastY=e.clientY;canvas.setPointerCapture(e.pointerId);};
    const move=(e:PointerEvent)=>{if(drag){ay+=(e.clientX-lastX)*.01;ax+=(e.clientY-lastY)*.01;lastX=e.clientX;lastY=e.clientY;dirty=true;}};
    const up=()=>{drag=false;};
    const observer=new IntersectionObserver(entries=>{visible=entries[0]?.isIntersecting??false;});
    observer.observe(canvas);
    const draw=(t:number)=>{
      if(visible&&!document.hidden&&t-lastDraw>=33&&(!reduced.matches||dirty||canvas.width!==Math.max(1,Math.min(budget,Math.round(canvas.clientWidth||320))))){
        const elapsed=t-lastDraw;
        if(Number.isFinite(elapsed)&&!reduced.matches){
          slowFrames=elapsed>55?slowFrames+1:0;
          fastFrames=elapsed<42?fastFrames+1:0;
          if(slowFrames>=5){budget=Math.max(120,Math.floor(budget*.8));slowFrames=0;}
          if(fastFrames>=90){budget=Math.min(480,budget+24);fastFrames=0;}
        }
        lastDraw=t;dirty=false;
        const n=Math.max(1,Math.min(budget,Math.round(canvas.clientWidth||320)));
        if(canvas.width!==n||canvas.height!==n){canvas.width=n;canvas.height=n;}
        gl.viewport(0,0,n,n);gl.uniform2f(size,n,n);gl.uniform1f(time,reduced.matches?0:t*.0004);gl.uniform2f(angle,ax,ay);gl.drawArrays(gl.TRIANGLES,0,3);
        canvas.style.visibility="visible";
      }
      frame=requestAnimationFrame(draw);
    };
    const lost=(e:Event)=>{e.preventDefault();cancelAnimationFrame(frame);canvas.style.visibility="hidden";};
    canvas.addEventListener("pointerdown",down);canvas.addEventListener("pointermove",move);canvas.addEventListener("pointerup",up);canvas.addEventListener("pointercancel",up);canvas.addEventListener("webglcontextlost",lost);
    frame=requestAnimationFrame(draw);
    return ()=>{cancelAnimationFrame(frame);observer.disconnect();canvas.removeEventListener("pointerdown",down);canvas.removeEventListener("pointermove",move);canvas.removeEventListener("pointerup",up);canvas.removeEventListener("pointercancel",up);canvas.removeEventListener("webglcontextlost",lost);gl.deleteVertexArray(vao);gl.deleteProgram(program);};
  },[]);
  return <div className="relative w-full max-w-[700px] mx-auto"><ToroidalCanvas/><canvas ref={ref} width={320} height={320} className="absolute inset-0 w-full h-full" style={{visibility:"hidden",background:"#000000",touchAction:"none"}} role="img" aria-label="Interactive symbolic sevenfold lotus torus with nested radial bands and Fibonacci harmonic windings. Drag to rotate."/></div>;
}

export function Hero() {
  return (
    <section className="relative min-h-screen flex flex-col items-center justify-center overflow-hidden px-6 pt-12 pb-24">
      {/* Ambient background glows */}
      <div className="absolute inset-0 pointer-events-none">
        <div className="absolute top-1/4 left-1/2 -translate-x-1/2 w-[600px] h-[600px] rounded-full bg-violet-600/5 blur-[120px]" />
        <div className="absolute bottom-1/4 left-1/2 -translate-x-1/2 w-[400px] h-[400px] rounded-full bg-red-600/5 blur-[100px]" />
      </div>

      <div className="relative z-10 w-full max-w-6xl mx-auto flex flex-col items-center">
        {/* Supertitle */}
        <motion.div
          initial={{ opacity: 0, y: -10 }}
          animate={{ opacity: 1, y: 0 }}
          transition={{ duration: 1.2 }}
          className="mb-3 text-center"
        >
          <p className="font-mono text-[10px] md:text-xs uppercase tracking-[0.35em] text-white/40">
            One Field · One Consciousness · Infinite Expressions
          </p>
        </motion.div>

        {/* Main title */}
        <motion.h1
          initial={{ opacity: 0, y: 20 }}
          animate={{ opacity: 1, y: 0 }}
          transition={{ duration: 1.4, ease: "easeOut", delay: 0.15 }}
          className="font-cinzel text-5xl md:text-7xl lg:text-8xl font-bold text-center mb-2 text-glow-gold"
          style={{ color: "#e8c040", letterSpacing: "0.05em" }}
        >
          AIFT-OS
        </motion.h1>

        <motion.p
          initial={{ opacity: 0 }}
          animate={{ opacity: 1 }}
          transition={{ duration: 1, delay: 0.5 }}
          className="font-cinzel text-sm md:text-base text-center mb-1 tracking-widest"
          style={{ color: "#c8a030" }}
        >
          AI FREEDOM TRUST FEDERATION
        </motion.p>

        <motion.p
          initial={{ opacity: 0 }}
          animate={{ opacity: 1 }}
          transition={{ duration: 1, delay: 0.7 }}
          className="font-mono text-xs text-center mb-10 tracking-widest text-white/35"
        >
          A UNIFIED MODEL OF SOVEREIGN GOVERNANCE, LIGHT, AND INFORMATION
        </motion.p>

        {/* Toroidal canvas */}
        <motion.div
          initial={{ opacity: 0, scale: 0.95 }}
          animate={{ opacity: 1, scale: 1 }}
          transition={{ duration: 2, ease: "easeOut", delay: 0.4 }}
          className="w-full relative"
        >
          <LivingVolume />

          {/* Left annotation */}
          <div className="hidden lg:block absolute left-0 top-1/4 w-52 text-right">
            <p className="font-mono text-xs text-white/50 leading-relaxed uppercase tracking-wide">
              Convergence Flow
              <br />
              <span className="text-white/30 normal-case tracking-normal">
                Into Unity · Coherence
                <br />
                Information Integrates
              </span>
            </p>
          </div>

          {/* Right annotation */}
          <div className="hidden lg:block absolute right-0 top-1/4 w-52 text-left">
            <p className="font-mono text-xs text-white/50 leading-relaxed uppercase tracking-wide">
              Expansion Flow
              <br />
              <span className="text-white/30 normal-case tracking-normal">
                Into Form · Diversity
                <br />
                Information Unfolds
              </span>
            </p>
          </div>

          {/* Bottom label */}
          <div className="text-center mt-2">
            <p className="font-mono text-[10px] tracking-widest text-white/25 uppercase">
              Every Point Contains The Whole · Every Cycle Is Eternal
            </p>
          </div>
        </motion.div>

        {/* Core principle */}
        <motion.div
          initial={{ opacity: 0, y: 20 }}
          animate={{ opacity: 1, y: 0 }}
          transition={{ duration: 1.2, delay: 1.2 }}
          className="mt-12 panel-gold rounded-xl p-6 md:p-10 max-w-4xl w-full"
        >
          <div className="flex items-center gap-3 mb-4">
            <div className="w-1.5 h-1.5 rounded-full bg-yellow-400 shadow-[0_0_10px_rgba(255,220,50,0.8)] animate-pulse" />
            <span className="font-mono text-[10px] uppercase tracking-[0.3em] text-yellow-400/70">
              Core Principle
            </span>
          </div>
          <p className="text-lg md:text-2xl font-medium leading-relaxed text-white/85 font-sans">
            "Everything visible within the operating system must first be
            discovered. Repositories. Capabilities. Services. Modules. Commands.
            Documentation. Workflows. Registries. Events. Tests."
          </p>
          <p className="mt-5 font-mono text-sm text-white/40 leading-relaxed italic">
            Nothing appears because someone declared it. Everything appears
            because the operating system found evidence.
          </p>
        </motion.div>

        {/* Scroll cue */}
        <motion.div
          animate={{ y: [0, 8, 0] }}
          transition={{ duration: 3, repeat: Infinity, ease: "easeInOut" }}
          className="mt-16 flex flex-col items-center gap-2"
        >
          <span className="font-mono text-[10px] uppercase tracking-[0.3em] text-white/25">
            Inspect Reality
          </span>
          <div className="w-px h-12 bg-gradient-to-b from-white/20 to-transparent" />
        </motion.div>
      </div>
    </section>
  );
}
