import {createWorkspaceFS, createGxTerminal} from '../browser.mjs';

export async function checkBrowserTerminal(wasm) {
  globalThis.fs = createWorkspaceFS({'/project':null});
  const handlers = new Map();
  function subscribe(name, callback) {
    handlers.set(name, callback);
    return () => handlers.delete(name);
  }
  const decoder = new TextDecoder();
  let screen = '', drained = false;
  const terminal = {
    cols:80, rows:24,
    write(bytes) { screen += decoder.decode(bytes, {stream:true}); if (screen.includes('fixture answer')) answerSeen(); },
    drain() { drained = true; },
    onData: cb => subscribe('data', cb),
    onKeyData: cb => subscribe('key', cb),
    onResize: cb => subscribe('resize', cb),
  };
  const savedFetch = globalThis.fetch;
  let prompt, answerSeen;
  const answer = new Promise(resolve => { answerSeen = resolve; });
  globalThis.fetch = async (url, init) => {
    if (String(url).endsWith('/models')) return Response.json({data:[{id:'fixture'}]});
    const body = JSON.parse(await new Response(init.body).text());
    prompt = body.messages.filter(m => m.role === 'user').at(-1)?.content;
    return new Response('data: {"choices":[{"delta":{"content":"fixture answer"},"finish_reason":"stop"}]}\n\ndata: [DONE]\n\n',
      {headers:{'content-type':'text/event-stream'}});
  };
  const options = {wasm, terminal, workspace:'/project', stateDir:'/profile', model:'fixture', apiKey:'fixture'};
  const term = await createGxTerminal(options);
  try {
    await term.interactive;
    if (!drained || !screen.includes('gx')) throw new Error('composer missing at interactive readiness: ' + screen);
    terminal.cols = 60;
    handlers.get('resize')();
    term.write('hellx\x7fo\r');
    await Promise.race([answer, term.exited.then(() => { throw new Error('terminal exited before model answer'); })]);
    if (!JSON.stringify(prompt).includes('hello')) throw new Error('composer edit missing from prompt');
    handlers.get('data')('/versio');
    handlers.get('key')('n\r');
    term.write('/quit\r');
    if (await term.exited !== 0 || handlers.size || !screen.includes('gx> /version')) throw new Error('browser terminal command failed: ' + screen);
    const next = await createGxTerminal(options);
    await next.interactive;
    next.abort();
    if (await next.exited !== 130 || handlers.size) throw new Error('terminal abort left active subscriptions');
  } finally { term.abort(); globalThis.fetch = savedFetch; }
}
