import {createWorkspaceFS, serveACP} from '../browser.mjs';

export async function checkBrowserTurn(wasm) {
  const root = '/project';
  const secret = 'Read from the browser workspace.';
  globalThis.fs = createWorkspaceFS({'/project/note.txt': secret});
  const originalFetch = globalThis.fetch;
  let requests = 0;
  globalThis.fetch = async (url, init) => {
    if (String(url).endsWith('/models')) return Response.json({data:[{id:'fixture'}]});
    if (!String(url).endsWith('/chat/completions')) throw new Error('unexpected provider URL: ' + url);
    const body = JSON.parse(await new Response(init.body).text());
    const result = body.messages.find(m => m.role === 'tool' && m.tool_call_id === 'read');
    requests++;
    if (requests === 2 && !JSON.stringify(result)?.includes(secret)) throw new Error('missing file contents in model request');
    if (requests > 2) throw new Error('unexpected extra model request');
    const delta = requests === 1 ? {tool_calls:[{index:0, id:'read', type:'function',
      function:{name:'read_file', arguments:'{"path":"note.txt"}'}}]} : {content:'Checked.'};
    const frame = {choices:[{delta, finish_reason:requests === 1 ? 'tool_calls' : 'stop'}]};
    return new Response('data: ' + JSON.stringify(frame) + '\n\ndata: [DONE]\n\n', {headers:{'content-type':'text/event-stream'}});
  };
  const wire = new TransformStream();
  const input = wire.writable.getWriter();
  let buffered = '', text = '', pending;
  const output = new WritableStream({write(bytes) {
    buffered += new TextDecoder().decode(bytes);
    while (buffered.includes('\n')) {
      const end = buffered.indexOf('\n');
      const frame = JSON.parse(buffered.slice(0, end));
      buffered = buffered.slice(end + 1);
      if (frame.method === 'session/update') {
        const update = frame.params.update;
        if (update.sessionUpdate === 'agent_message_chunk') text += update.content.text;
      }
      if (frame.id === pending?.id && pending) {
        if (frame.error) pending.reject(new Error(frame.error.message));
        else pending.resolve(frame.result);
      }
    }
  }});
  const abort = new AbortController();
  const running = serveACP({wasm, workspace:root, stateDir:'/profile', model:'fixture', apiKey:'fixture',
    permissionMode:'full-access', baseURL:'https://fixture.invalid/v1', signal:abort.signal}, wire.readable, output);
  async function request(id, method, params) {
    const reply = new Promise((resolve, reject) => { pending = {id, resolve, reject}; });
    await input.write(new TextEncoder().encode(JSON.stringify({jsonrpc:'2.0', id, method, params}) + '\n'));
    return reply;
  }
  try {
    await Promise.race([running.then(() => { throw new Error('core exited early'); }), (async () => {
      await request(1, 'initialize', {protocolVersion:1, clientCapabilities:{}, _meta:{fx:{terminal:false}}});
      const {sessionId} = await request(2, 'session/new', {cwd:root, mcpServers:[]});
      const turn = await request(3, 'session/prompt', {sessionId, prompt:[{type:'text', text:'Read note.txt.'}]});
      if (turn.stopReason !== 'end_turn' || requests !== 2 || !text.endsWith('Checked.')) throw new Error('incomplete tool turn: ' + JSON.stringify({turn, requests, text}));
    })()]);
    await input.close();
    await running;
  } finally {
    abort.abort();
    await running.catch(() => {});
    globalThis.fetch = originalFetch;
  }
}
