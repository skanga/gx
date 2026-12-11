import {createWorkspaceFS, createGxEngine, createGxAgent, createMemoryPersistence} from '../browser.mjs';

export async function checkBrowserTurn(wasm) {
  const root = '/project';
  const secret = 'Read from the browser workspace.';
  globalThis.fs = createWorkspaceFS({'/project/note.txt': secret}, {writable:true});
  const originalFetch = globalThis.fetch;
  let requests = 0;
  globalThis.fetch = async (url, init) => {
    if (String(url).endsWith('/models')) return Response.json({data:[{id:'fixture'}]});
    if (!String(url).endsWith('/chat/completions')) throw new Error('unexpected provider URL: ' + url);
    const body = JSON.parse(await new Response(init.body).text());
    const result = body.messages.find(m => m.role === 'tool' && m.tool_call_id === 'read');
    requests++;
    if (requests === 2 && !JSON.stringify(result)?.includes(secret)) throw new Error('missing file contents in model request');
    if (requests === 3 && !JSON.stringify(result)?.includes(secret)) throw new Error('restored checkpoint lost the tool output');
    const delta = requests === 1 ? {tool_calls:[{index:0, id:'read', type:'function',
      function:{name:'read_file', arguments:'{"path":"note.txt"}'}}]} : {content:'Checked.'};
    const frame = {choices:[{delta, finish_reason:requests === 1 ? 'tool_calls' : 'stop'}]};
    return new Response('data: ' + JSON.stringify(frame) + '\n\ndata: [DONE]\n\n', {headers:{'content-type':'text/event-stream'}});
  };
  const options = {wasm, workspace:root, stateDir:'/profile', model:'fixture', apiKey:'fixture',
    permissionMode:'full-access', baseURL:'https://fixture.invalid/v1'};
  let engine;
  try {
    // One cancelled session must release its caller while another can still use the asset.
    let releaseAsset;
    const asset = new Promise(resolve => { releaseAsset = resolve; });
    const stop = new AbortController();
    const opening = createGxEngine({...options, wasm:asset, signal:stop.signal});
    stop.abort(new Error('cancelled asset wait'));
    try {
      await opening;
      throw new Error('cancelled engine unexpectedly opened');
    } catch (error) {
      if (error !== stop.signal.reason) throw error;
    }
    releaseAsset(wasm);
    engine = await createGxEngine({...options, wasm:asset});
    const events = [];
    const turn = engine.prompt('Read note.txt.');
    for await (const event of turn) events.push(event);
    if ((await turn.result).stopReason !== 'end_turn' || requests !== 2 ||
        events.filter(e => e.type === 'text_delta').map(e => e.delta).join('') !== 'Checked.' ||
        !events.some(e => e.type === 'tool_end' && e.name === 'read_file' && !e.isError)) {
      throw new Error('incomplete browser turn: ' + JSON.stringify(events));
    }
    const checkpoint = await engine.checkpoint();
    await engine.close();
    engine = await createGxEngine({...options, checkpoint});
    if ((await engine.prompt('Recall the file.').result).stopReason !== 'end_turn' || requests !== 3) {
      throw new Error('browser checkpoint restore did not continue the conversation');
    }
    await engine.close();
    const agent = createGxAgent(options);
    try {
      const session = agent.session('browser');
      const prompt = () => session.prompt('Hello', {messageId:'first'}).result;
      if ((await prompt()).stopReason !== 'end_turn' || !(await prompt()).repeated || requests !== 4) {
        throw new Error('durable browser agent repeated a delivered prompt');
      }
    } finally { await agent.close(); }
    await checkToolHandoff(options);
    await checkWorkspaceEdit(options);
    await checkImagePrompts(options);
    await checkConcurrentFetch(options);
    await checkPendingFetchCancellation(options);
  } finally {
    await engine?.close();
    globalThis.fetch = originalFetch;
  }
}

async function checkToolHandoff(options) {
  const persistence = createMemoryPersistence();
  let starts = 0;
  let requests = 0;
  let started;
  const running = new Promise(resolve => { started = resolve; });
  const tools = {
    lookup: {
      description: 'Look up a value', inputSchema: {type:'object', properties:{}},
      idempotent: true,
      async execute(_, {signal}) {
        starts++;
        if (starts > 1) return 'resumed lookup';
        started();
        await new Promise(resolve => signal.addEventListener('abort', resolve, {once:true}));
        throw signal.reason;
      },
    },
  };
  globalThis.fetch = async (url, init) => {
    if (String(url).endsWith('/models')) return Response.json({data:[{id:'fixture'}]});
    const body = JSON.parse(await new Response(init.body).text());
    if (String(url) !== 'https://custom.invalid/v1/chat/completions' || body.temperature !== 0.25 ||
        init.redirect !== 'error' || init.credentials !== 'omit' || init.headers.get('Authorization') !== 'Bearer fixture' ||
        !body.messages.some(m => m.role === 'system' && JSON.stringify(m.content).includes('Browser fixture instructions.'))) {
      throw new Error('custom browser provider settings or instructions missing');
    }
    requests++;
    if (requests === 2 && !body.messages.some(m => m.role === 'tool' && JSON.stringify(m.content).includes('resumed lookup'))) {
      throw new Error('resumed provider request lost the tool result');
    }
    const delta = requests === 1 ? {tool_calls:[{index:0, id:'lookup-1', type:'function',
      function:{name:'lookup', arguments:'{}'}}]} : {content:'Lookup complete.'};
    const frame = {choices:[{delta, finish_reason:requests === 1 ? 'tool_calls' : 'stop'}]};
    return new Response('data: ' + JSON.stringify(frame) + '\n\ndata: [DONE]\n\n', {headers:{'content-type':'text/event-stream'}});
  };
  const config = {...options, tools, persistence, baseURL:undefined, instructions:'Browser fixture instructions.',
    provider:{name:'fixtureChat', baseUrl:'https://custom.invalid/v1', models:{fixture:{request:{temperature:0.25}}}}};
  let engine = await createGxEngine(config);
  try {
    const turn = engine.prompt('Look up a value.', {turnId:'lookup-turn'});
    await Promise.race([running, turn.result.then(() => { throw new Error('tool never started'); })]);
    turn.cancel({reason:'handoff'});
    if ((await turn.result).stopReason !== 'cancelled') throw new Error('handoff did not cancel the turn');
    await engine.close();
    engine = await createGxEngine(config);
    const resumed = engine.resume({onAmbiguous: () => 'rerun'});
    if (resumed?.id !== 'lookup-turn' || (await resumed.result).stopReason !== 'end_turn' ||
        starts !== 2 || requests !== 2 || engine.resume() !== null) {
      throw new Error('browser engine did not finish the interrupted tool turn');
    }
  } finally { await engine.close(); }
}

async function checkWorkspaceEdit(options) {
  const path = 'new/answer.txt';
  const calls = [
    ['write_file', {path, content:'original'}],
    ['write_file', {path, content:'replaced'}],
    ['read_file', {path}],
  ];
  let step = 0;
  globalThis.fetch = async (url, init) => {
    if (String(url).endsWith('/models')) return Response.json({data:[{id:'fixture'}]});
    const body = JSON.parse(await new Response(init.body).text());
    const call = calls[step++];
    if (!call && !JSON.stringify(body.messages.filter(m => m.role === 'tool').at(-1)).includes('replaced')) {
      throw new Error('model could not read the edited file');
    }
    const delta = call ? {tool_calls:[{index:0, id:'edit-' + step, type:'function',
      function:{name:call[0], arguments:JSON.stringify(call[1])}}]} : {content:'Done.'};
    const frame = {choices:[{delta, finish_reason:call ? 'tool_calls' : 'stop'}]};
    return new Response('data: ' + JSON.stringify(frame) + '\n\ndata: [DONE]\n\n', {headers:{'content-type':'text/event-stream'}});
  };
  const engine = await createGxEngine(options);
  try {
    const turn = engine.prompt('Create, replace and read the file.');
    for await (const event of turn) {
      if (event.type === 'tool_end' && event.isError) throw new Error(event.name + ': ' + event.content);
    }
    const bytes = globalThis.fs.snapshot()['/project/' + path];
    if ((await turn.result).stopReason !== 'end_turn' || step !== 4 || new TextDecoder().decode(bytes) !== 'replaced') {
      throw new Error('host could not review the edited workspace');
    }
  } finally { await engine.close(); }
}

async function checkConcurrentFetch(options) {
  let arrived;
  const bothStarted = new Promise(resolve => { arrived = resolve; });
  const requests = [];
  async function run(label) {
    const engine = await createGxEngine({...options, apiKey:label, async fetch(url, init) {
      if (url.endsWith('/models')) return Response.json({data:[{id:'fixture'}]});
      const body = JSON.parse(await new Response(init.body).text());
      requests.push({label, token:init.headers.get('Authorization'), prompt:body.messages.at(-1).content,
        redirect:init.redirect, credentials:init.credentials});
      if (requests.length === 2) arrived();
      await bothStarted;
      const frame = {choices:[{delta:{content:label}, finish_reason:'stop'}]};
      return new Response('data: ' + JSON.stringify(frame) + '\n\ndata: [DONE]\n\n',
        {headers:{'content-type':'text/event-stream'}});
    }});
    try {
      const turn = engine.prompt(label);
      let reply = '';
      for await (const event of turn) if (event.type === 'text_delta') reply += event.delta;
      if (reply !== label || (await turn.result).stopReason !== 'end_turn') throw new Error('misrouted browser response');
    } finally { await engine.close(); }
  }
  await Promise.all([run('first'), run('second')]);
  if (requests.length !== 2 || requests.some(r => r.token !== 'Bearer ' + r.label ||
      !JSON.stringify(r.prompt).includes(r.label) || r.redirect !== 'error' || r.credentials !== 'omit')) {
    throw new Error('browser engines did not isolate their fetch requests');
  }
}

async function checkPendingFetchCancellation(options) {
  let notifyRequest, releaseResponse, notifyDiscard;
  const requested = new Promise(resolve => { notifyRequest = resolve; });
  const pending = new Promise(resolve => { releaseResponse = resolve; });
  const discarded = new Promise(resolve => { notifyDiscard = resolve; });
  const engine = await createGxEngine({...options, fetch(url, init) {
    if (url.endsWith('/models')) return Promise.resolve(Response.json({data:[{id:'fixture'}]}));
    notifyRequest(init.signal);
    return pending;
  }});
  try {
    const turn = engine.prompt('Wait for headers.');
    const signal = await requested;
    turn.cancel();
    if ((await turn.result).stopReason !== 'cancelled' || !signal.aborted) {
      throw new Error('request awaiting headers did not cancel');
    }
  } finally {
    releaseResponse(new Response(new ReadableStream({cancel: notifyDiscard})));
    await engine.close();
  }
  await discarded;
}

async function checkImagePrompts(options) {
  const png = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jP0cAAAAASUVORK5CYII=';
  const gray = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAAAAAA6fptVAAAACklEQVR42mNkAAAAAgAB4iG8MwAAAABJRU5ErkJggg==';
  const bytes = Uint8Array.from(atob(png), ch => ch.charCodeAt(0));
  const resized = Uint8Array.from(atob(gray), ch => ch.charCodeAt(0));
  // Browser clients can receive a genuine Blob from a different window.
  const frame = globalThis.document?.createElement('iframe');
  if (frame) document.body.append(frame);
  const BlobClass = frame?.contentWindow.Blob ?? Blob;
  const sourceRef = 'host:oversized-original';
  let content;
  async function fetch(url, init) {
    if (url.endsWith('/models')) return Response.json({data:[{id:'fixture'}]});
    const body = JSON.parse(await new Response(init.body).text());
    content = body.messages.filter(message => message.role === 'user').at(-1)?.content;
    const event = {choices:[{delta:{content:'Seen.'}, finish_reason:'stop'}]};
    return new Response('data: ' + JSON.stringify(event) + '\n\ndata: [DONE]\n\n', {headers:{'content-type':'text/event-stream'}});
  }
  try {
    for (const resizing of [false, true]) {
      const source = bytes.slice();
      let conversions = 0;
      const resizeImage = ({bytes: input, mimeType}) => {
        conversions++;
        if (mimeType !== 'image/png' || input[0] !== bytes[0]) throw new Error('resize hook received altered pixels');
        return {bytes:resized, mimeType};
      };
      const provider = {name:'imageFixture', baseUrl:options.baseURL, models:{fixture:{supportsVision:true}}};
      let promptFrame;
      const onEvent = event => {
        if (event.type === 'acp.send' && event.message.method === 'session/prompt') promptFrame = event.message;
      };
      const engine = await createGxEngine({...options, baseURL:undefined, provider, fetch, onEvent, ...(resizing && {resizeImage})});
      try {
        content = undefined;
        const blocks = [{type:'image', data:new BlobClass([bytes], {type:'image/png'})},
          {type:'image', data:source, mimeType:'image/png'}];
        if (!resizing) blocks.push({type:'image', data:new Uint8Array(4 * 1024 * 1024), mimeType:'image/png', sourceRef});
        const turn = engine.prompt(blocks);
        source.fill(0);
        const result = await turn.result;
        const sent = promptFrame?.params.prompt;
        if (!sent || sent.some(block => block.data !== undefined) ||
            sent[0]._meta?.fx?.attachment !== 0 || sent[1]._meta?.fx?.attachment !== 1 ||
            (!resizing && sent[2]._meta?.fx?.attachment !== undefined)) {
          throw new Error('SDK image frame must carry one reference per transmitted image');
        }
        const images = Array.isArray(content) ? content.filter(p => p.type === 'image_url') : [];
        if (result.stopReason !== 'end_turn' || images.length !== 2 ||
            images.some(p => p.image_url.url !== 'data:image/png;base64,' + (resizing ? gray : png)) ||
            conversions !== (resizing ? 2 : 0) || (!resizing && !JSON.stringify(content).includes(sourceRef))) {
          throw new Error('unexpected browser image prompt: ' + JSON.stringify(content)?.slice(0, 2000));
        }
      } finally { await engine.close(); }
    }
  } finally { frame?.remove(); }
}
