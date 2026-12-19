// Port of fx/sdk/tests/test-agent-images.mjs. See notices/fx-LICENSE.
import assert from 'node:assert/strict';
import {createGxEngine} from '../node.mjs';

export async function checkGatewayImages(host) {
  const model = 'sdk/proxied-vision-model';
  const data = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jP0cAAAAASUVORK5CYII=';
  const image = {type:'image', mimeType:'image/png', data};
  const bodies = [];
  let catalogs = 0;
  const options = {...host, provider:'gateway', apiKey:'fixture', model,
    fetch(url, init) {
      if (init.method === 'GET') {
        catalogs++;
        return new Response('', {status:405});
      }
      bodies.push(JSON.parse(new TextDecoder().decode(init.body)));
      return new Response('data: {"type":"text-delta","delta":"ok"}\n\n' +
        'data: {"type":"finish","finishReason":{"unified":"stop","raw":"stop"},"usage":{"inputTokens":{"total":3},"outputTokens":{"total":2}}}\n\n' +
        'data: [DONE]\n\n', {headers:{'content-type':'text/event-stream'}});
    },
  };
  const blocked = await createGxEngine(options);
  try {
    await assert.rejects(blocked.prompt([image]).result, /Image prompts are unavailable for the selected model/);
    assert.equal(bodies.length, 0);
  } finally { await blocked.close(); }
  assert.equal(catalogs, 1);
  for (const modelCatalog of [[], [{id:model, type:'language', tags:['file-input','tool-use']}]]) {
    const unavailable = await createGxEngine({...options, modelCatalog});
    try {
      await assert.rejects(unavailable.prompt([image]).result, /Image prompts are unavailable for the selected model/);
      assert.equal(bodies.length, 0);
    } finally { await unavailable.close(); }
  }
  const modelCatalog = [{id:model, type:'language', tags:['tool-use','vision']}];
  const first = await createGxEngine({...options, modelCatalog});
  let checkpoint;
  try {
    const turn = first.prompt([{type:'text', text:'remember this image'}, {...image, data:new Blob([Buffer.from(data,'base64')],{type:image.mimeType})}]);
    assert.equal((await turn.result).stopReason, 'end_turn');
    checkpoint = await first.checkpoint();
    const concurrent = await Promise.all(Array.from({length:16}, () => first.checkpoint()));
    for (const copy of concurrent) assert.deepEqual(copy, checkpoint);
  } finally { await first.close(); }
  const bytes = Buffer.from(checkpoint);
  assert.ok(bytes.includes(Buffer.from(data,'base64')));
  assert.ok(!bytes.includes(Buffer.from(data)));
  const restored = await createGxEngine({...options, modelCatalog, checkpoint});
  try {
    assert.equal((await restored.prompt('describe it again').result).stopReason, 'end_turn');
  } finally { await restored.close(); }
  assert.equal(catalogs, 1);
  assert.equal(bodies.length, 2);
  for (const {prompt} of bodies) {
    const parts = prompt.filter(m => m.role === 'user').flatMap(m => m.content);
    assert.deepEqual(parts.filter(p => p.type === 'file'), [{type:'file',mediaType:image.mimeType,data:{type:'data',data}}]);
    assert.ok(parts.some(p => p.type === 'text' && p.text.includes('remember this image')));
  }
  // Vision alone is sufficient for a host tool's image, too.
  async function loadImages(images) {
    bodies.length = 0;
    const toolEngine = await createGxEngine({...options, modelCatalog,
      tools:[{name:'load_image', description:'Load an image', inputSchema:{type:'object'},
        execute:() => ({type:'libfx.tool-result', text:'host image', images})}],
      fetch(url, init) {
        if (bodies.length || init.method !== 'POST') return options.fetch(url, init);
        bodies.push(JSON.parse(new TextDecoder().decode(init.body)));
        const events = [
          {type:'tool-call', toolCallId:'pic', toolName:'load_image', input:'{}'},
          {type:'finish', finishReason:{unified:'tool-calls',raw:'tool_use'}, usage:{inputTokens:{total:3},outputTokens:{total:1}}},
        ];
        return new Response(events.map(e => 'data: ' + JSON.stringify(e) + '\n\n').join('') + 'data: [DONE]\n\n',
          {headers:{'content-type':'text/event-stream'}});
      },
    });
    try {
      assert.equal((await toolEngine.prompt('load the image').result).stopReason, 'end_turn');
      assert.equal(bodies.length, 2);
      return bodies[1];
    } finally { await toolEngine.close(); }
  }
  const followup = await loadImages([image]);
  const parts = followup.prompt.filter(m => m.role === 'user').flatMap(m => m.content);
  assert.deepEqual(parts.filter(p => p.type === 'file'), [{type:'file',mediaType:image.mimeType,data:{type:'data',data}}]);
  assert.ok(!followup.tools.some(t => t.name === 'vision'));
  assert.doesNotMatch(JSON.stringify(followup.prompt), /Tool images were retained but not sent/);

  // Two images fit the byte budget exactly until the JSON envelope is added.
  const padded = Buffer.alloc(3 * 1024 * 1024);
  Buffer.from(data, 'base64').copy(padded);
  const large = {...image, data:padded.toString('base64')};
  const refs = ['host:tool-envelope-1', 'host:tool-envelope-2'];
  const recovered = await loadImages(refs.map(sourceRef => ({...large, sourceRef})));
  const rejected = await loadImages([large, large]);
  for (const {prompt} of [recovered, rejected]) {
    assert.ok(!prompt.flatMap(m => m.content).some(p => p.type === 'file'));
  }
  for (const ref of refs) assert.ok(JSON.stringify(recovered.prompt).includes(ref));
  assert.match(JSON.stringify(rejected.prompt), /typed tool result exceeds the result limit/);

  bodies.length = 0;
  await checkImageHistory({...options, modelCatalog}, bodies);
}

async function checkImageHistory(options, bodies) {
  const header = Buffer.from([0xff,0xd8,0xff,0xc0,0,11,8,0,0,0,0,1,1]);
  header.writeUInt16BE(2224, 7);
  header.writeUInt16BE(3420, 9);
  const data = header.toString('base64');
  const images = Array.from({length:21}, (_, i) => ({
    type:'image', mimeType:'image/jpeg', data, sourceRef:'host:history-' + String(i+1).padStart(2,'0'),
  }));
  function check(count) {
    const parts = bodies.at(-1).prompt.filter(m => m.role === 'user').flatMap(m => m.content);
    const files = parts.filter(p => p.type === 'file');
    assert.equal(files.length, count > 20 ? 0 : count);
    for (const file of files) assert.equal(file.data.data, data);
    if (count <= 20) return;
    const notes = parts.filter(p => p.type === 'text').flatMap(p => p.text.split('\n')).filter(s => s.includes('not sent'));
    assert.equal(notes.length, count);
    for (const {sourceRef} of images) {
      assert.match(notes.find(line => line.includes(sourceRef)), /3420x2224.*at most 2000 per side/);
    }
  }
  function retained(checkpoint) {
    const bytes = Buffer.from(checkpoint);
    let copies = 0;
    for (let i = 0; (i = bytes.indexOf(header, i)) >= 0; i += header.length) copies++;
    assert.equal(copies, 21);
  }
  const ids = [];
  const engine = await createGxEngine({...options, onEvent(event) {
    if (event.type !== 'acp.send' || event.message.method !== 'session/prompt') return;
    for (const block of event.message.params.prompt) {
      if (block.type === 'image') ids.push(block._meta?.fx?.attachment);
    }
  }});
  let before, after;
  try {
    for (let n = 7; n <= 21; n += 7) {
      assert.equal((await engine.prompt(images.slice(n-7,n)).result).stopReason, 'end_turn');
      check(n);
      if (n === 14) before = await engine.checkpoint();
    }
    assert.equal((await engine.prompt('refer to the originals again').result).stopReason, 'end_turn');
    check(21);
    assert.deepEqual(ids, Array.from({length:21}, (_, i) => i+1));
    after = await engine.checkpoint();
    retained(after);
  } finally { await engine.close(); }
  for (const [checkpoint,count] of [[after,21],[before,14]]) {
    const restored = await createGxEngine({...options,checkpoint});
    try {
      assert.ok(Buffer.from(await restored.checkpoint()).equals(Buffer.from(checkpoint)), 'checkpoint changed on restore');
      assert.equal((await restored.prompt('inspect the originals').result).stopReason, 'end_turn');
      check(count);
      if (count === 21) retained(await restored.checkpoint());
    } finally { await restored.close(); }
  }
  assert.equal(bodies.length, 6);
}
