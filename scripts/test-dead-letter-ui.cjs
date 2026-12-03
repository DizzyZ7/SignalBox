const vm = require('node:vm'); const fs = require('node:fs'); const assert = require('node:assert/strict');
const els = new Map(); let ready = true, response, pending, calls = [], confirmed = true;
const ctx = { $: id => { if (!els.has(id)) els.set(id, { innerHTML:'', textContent:'', disabled:false, querySelectorAll:()=>[] }); return els.get(id); }, escapeHTML: v=>String(v??'').replaceAll('&','&amp;').replaceAll('<','&lt;').replaceAll('>','&gt;').replaceAll('"','&quot;').replaceAll("'",'&#039;'), shortID: v=>v, formatDate:v=>v, settingsReady:()=>ready, api:async(path,opts)=>{calls.push([path,opts]);return pending?await pending:response;}, window:{confirm:()=>confirmed}, loadDeliveries:async()=>{},loadStats:async()=>{},openEventHistory:()=>{} };
vm.createContext(ctx); vm.runInContext(fs.readFileSync(__dirname+'/../internal/httpapi/admin/dlq.js','utf8'),ctx);
(async()=>{
 const row={id:'<script>"',event_id:'evt',channel:'http',attempts:3,max_attempts:3,updated_at:'2026-01-01',source_active:true};
 let html=ctx.deadLetterRow(row); assert(!html.includes('<script>'));assert(html.includes('data-redrive='));assert(html.includes('data-dlq-history='));
 assert(!ctx.deadLetterRow({...row,source_active:false}).includes('data-redrive='));assert(!ctx.deadLetterRow({...row,redrive_id:'child',redrive_status:'sent'}).includes('data-redrive='));assert(ctx.deadLetterRow({...row,redrive_id:'child',redrive_status:'sent'}).includes('Redriven (sent)'));
 response={items:[row],has_more:true};await ctx.loadDeadLetters(25);assert.equal(els.get('dlqPrev').disabled,false);assert.equal(els.get('dlqNext').disabled,false);assert(calls[0][0].includes('offset=25'));
 ready=false;await ctx.loadDeadLetters();assert.equal(els.get('dlqTable').innerHTML,'');assert.equal(calls.length,1);ready=true;
 let resolve;pending=new Promise(r=>resolve=r);let p=ctx.loadDeadLetters();ctx.clearDeadLetters();resolve(response);await p;assert.equal(els.get('dlqTable').innerHTML,'');pending=null;
 confirmed=false;const btn={disabled:false,dataset:{redrive:'a/b'}};const n=calls.length;await ctx.redriveDeadLetter(btn);assert.equal(calls.length,n);confirmed=true;await ctx.redriveDeadLetter(btn);assert(calls.some(([path,opts])=>path==='/v1/deliveries/a%2Fb/redrive'&&opts.method==='POST'));assert.equal(btn.disabled,false);
 console.log('PASS: rendering/escaping, disabled sources, redriven status, pagination, auth clearing, stale response, confirmation, encoded POST');
})().catch(e=>{console.error(e);process.exitCode=1});
