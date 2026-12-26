import assert from 'node:assert/strict';
const empty=new Uint8Array(0);
const download=Buffer.concat([Buffer.from('P25 remote clipboard'),Buffer.from([0,255])]);
const upload=Buffer.concat([Buffer.from('P25 client upload'),Buffer.from([0,254])]);
export async function exerciseExtensions(api) {
 const call=async(q,b=empty)=>{await api.begin(q,b);const r=await api.take();assert(r.metadata.ok,JSON.stringify(r.metadata));return r;};
 const o=(await call({operation:'file-offer'})).metadata.value;
 assert.equal(o.files[0].Name,'下载.bin');assert.equal(o.files[0].Size,download.length);
 assert.equal(typeof o.generation,'string');
 const a=await call({operation:'file-read',generation:o.generation,index:0,offset:'0',length:11});
 const b=await call({operation:'file-read',generation:o.generation,index:0,offset:'11',length:download.length-11});
 assert.deepEqual(Buffer.concat([Buffer.from(a.data),Buffer.from(b.data)]),download);
 const up=(await call({operation:'file-begin',files:[{Name:'upload.bin',Size:upload.length}]})).metadata.value;
 await call({operation:'file-write',generation:up.generation,index:0,offset:'0'},upload.subarray(0,9));
 await call({operation:'file-write',generation:up.generation,index:0,offset:'9'},upload.subarray(9));
 await call({operation:'file-finish',generation:up.generation});
 const tree=(await call({operation:'semantic-snapshot'})).metadata.value;
 assert(tree.Nodes.length>=2);assert(tree.Nodes.every(n=>!n.Name&&!String(n.Ref).includes('local-')));
 const btn=tree.Nodes.find(x=>x.Role==='button');assert(btn?.Actions?.length);
 await call({operation:'semantic-action',ref:btn.Ref,action:{Kind:'invoke',Name:'press'}});
 await api.begin({operation:'semantic-action',ref:btn.Ref,action:{Kind:'invoke',Name:'press'}},empty);
 const denied=await api.take();assert.equal(denied.metadata.ok,false);
 const targets=(await call({operation:'virtual-outputs'})).metadata.value;
 assert.equal(targets[0].ID,'fixture-output');assert.equal(targets[0].Enabled,false);
 await call({operation:'virtual-output-set',virtualID:'fixture-output',enabled:true});
 const changed=(await call({operation:'virtual-outputs'})).metadata.value;
 assert.equal(changed[0].Enabled,true);
 console.log('PASS actual Session extension peer: binary download/upload, private semantic geometry and one-time action, virtual topology fixture');
}
