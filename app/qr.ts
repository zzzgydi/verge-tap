// QR version 3-L, byte mode, mask 0. The short local certificate URL fits one block.
export function qrModules(text: string) {
  const payload = [...new TextEncoder().encode(text)];
  const bits: number[] = [];
  const write = (value: number, width: number) => { for (let i=width-1; i>=0; i--) bits.push((value>>>i)&1); };
  write(4,4); write(payload.length,8);
  for (const byte of payload) write(byte,8);
  write(0,4);
  while (bits.length%8) bits.push(0);
  const codewords: number[] = [];
  for (let i=0; i<bits.length; i+=8) codewords.push(bits.slice(i,i+8).reduce((byte,bit)=>(byte<<1)|bit,0));
  for (let pad=0; codewords.length<55; pad++) codewords.push(pad%2 ? 17 : 236);
  const multiply = (left: number, right: number) => {
    let result = 0;
    while (right) {
      if (right&1) result ^= left;
      right >>>= 1;
      left = (left<<1) ^ ((left&128) ? 0x11d : 0);
    }
    return result;
  };
  let divisor = [1], root = 1;
  for (let i=0; i<15; i++) {
    const next = Array(divisor.length+1).fill(0);
    divisor.forEach((value,index)=>{ next[index] ^= value; next[index+1] ^= multiply(value,root); });
    divisor = next;
    root = multiply(root,2);
  }
  const remainder = Array(15).fill(0);
  for (const byte of codewords) {
    const factor = byte ^ (remainder.shift() ?? 0);
    remainder.push(0);
    for (let i=0; i<15; i++) remainder[i] ^= multiply(factor,divisor[i+1]);
  }
  codewords.push(...remainder);
  const size = 29;
  const modules = Array.from({length:size},()=>Array<number | null>(size).fill(null));
  const mark = (x: number, y: number, value: number | boolean) => { if (x>=0 && x<size && y>=0 && y<size) modules[y][x] = value ? 1 : 0; };
  for (const [cx,cy] of [[3,3],[25,3],[3,25]]) {
    for (let y=-4; y<=4; y++) for (let x=-4; x<=4; x++) {
      const distance = Math.max(Math.abs(x),Math.abs(y));
      mark(cx+x,cy+y,distance!==2 && distance!==4);
    }
  }
  for (let i=8; i<size-8; i++) { mark(6,i,i%2===0); mark(i,6,i%2===0); }
  for (let y=-2; y<=2; y++) for (let x=-2; x<=2; x++) mark(22+x,22+y,Math.max(Math.abs(x),Math.abs(y))!==1);
  const formatBit = (i: number) => (0x77c4>>>i)&1;
  for (let i=0; i<6; i++) mark(8,i,formatBit(i));
  mark(8,7,formatBit(6)); mark(8,8,formatBit(7)); mark(7,8,formatBit(8));
  for (let i=9; i<15; i++) mark(14-i,8,formatBit(i));
  for (let i=0; i<8; i++) mark(size-1-i,8,formatBit(i));
  for (let i=8; i<15; i++) mark(8,size-15+i,formatBit(i));
  mark(8,size-8,1);
  let bitIndex = 0;
  for (let right=size-1, upwards=true; right>=1; right-=2, upwards=!upwards) {
    if (right===6) right=5;
    for (let edge=0; edge<size; edge++) {
      const y = upwards ? size-1-edge : edge;
      for (let column=0; column<2; column++) {
        const x = right-column;
        if (modules[y][x]!==null) continue;
        const bit = (codewords[bitIndex>>3] >>> (7-(bitIndex&7)))&1;
        mark(x,y,bit ^ Number((x+y)%2===0));
        bitIndex++;
      }
    }
  }
  return modules;
}
