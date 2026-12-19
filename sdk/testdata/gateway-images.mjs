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
  bodies.length = 0;
  const toolEngine = await createGxEngine({...options, modelCatalog,
    tools:[{name:'load_image', description:'Load an image', inputSchema:{type:'object'},
      execute:() => ({type:'libfx.tool-result', text:'host image', images:[image]})}],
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
    const followup = bodies[1];
    const parts = followup.prompt.filter(m => m.role === 'user').flatMap(m => m.content);
    assert.deepEqual(parts.filter(p => p.type === 'file'), [{type:'file',mediaType:image.mimeType,data:{type:'data',data}}]);
    assert.ok(!followup.tools.some(t => t.name === 'vision'));
    assert.doesNotMatch(JSON.stringify(followup.prompt), /Tool images were retained but not sent/);
  } finally { await toolEngine.close(); }

}
