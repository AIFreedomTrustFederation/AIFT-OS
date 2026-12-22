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
          <ToroidalCanvas />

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
