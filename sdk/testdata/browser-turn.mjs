import {createWorkspaceFS, createGxEngine, createGxAgent} from '../browser.mjs';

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
    engine = await createGxEngine(options);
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
  } finally {
    await engine?.close();
    globalThis.fetch = originalFetch;
  }
}
