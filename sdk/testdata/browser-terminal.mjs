import {createWorkspaceFS} from '../browser.mjs';
import {createGxTerminal} from '../wasm.mjs';

export async function checkBrowserTerminal(wasm) {
  globalThis.fs = createWorkspaceFS({'/project/answer.txt':'before\n'}, {writable:true});
  const handlers = new Map();
  function subscribe(name, callback) {
    handlers.set(name, callback);
    return () => handlers.delete(name);
  }
  const decoder = new TextDecoder();
  let screen = '', drained = false;
  const terminal = {
    cols:80, rows:24,
    write(bytes) {
      screen += decoder.decode(bytes, {stream:true});
      if (screen.includes('fixture answer')) answerSeen();
      if (screen.includes('partial answer')) partialSeen();
      if (screen.includes('resumed answer')) resumedSeen();
      if (screen.includes('Restored /project/answer.txt')) undoSeen();
    },
    drain() { drained = true; },
    onData: cb => subscribe('data', cb),
    onKeyData: cb => subscribe('key', cb),
    onResize: cb => subscribe('resize', cb),
  };

  let prompt, answerSeen, undoSeen, resumedHistory;
  let partialSeen, stopped, resumedSeen;
  const resumed = new Promise(resolve => { resumedSeen = resolve; });
  const partial = new Promise(resolve => { partialSeen = resolve; });
  const interrupted = new Promise(resolve => { stopped = resolve; });
  const undone = new Promise(resolve => { undoSeen = resolve; });
  const answer = new Promise(resolve => { answerSeen = resolve; });
  const fetch = async (url, init) => {
    if (String(url).endsWith('/models')) return Response.json({data:[{id:'fixture'}]});
    const body = JSON.parse(await new Response(init.body).text());
    prompt = body.messages.filter(m => m.role === 'user').at(-1)?.content;
    if (JSON.stringify(prompt).includes('Start a long reply')) {
      const chunk = 'data: {"choices":[{"delta":{"content":"partial answer"}}]}\n\n';
      const stream = new ReadableStream({
        start(controller) { controller.enqueue(new TextEncoder().encode(chunk)); },
        cancel() { stopped(); },
      });
      init.signal.addEventListener('abort', stopped, {once:true});
      return new Response(stream, {headers:{'content-type':'text/event-stream'}});
    }
    if (JSON.stringify(prompt).includes('Continue the task')) resumedHistory = body.messages;
    const edited = body.messages.some(m => m.role === 'tool');
    const delta = edited ? {content:resumedHistory ? 'resumed answer' : 'fixture answer'} : {tool_calls:[{index:0, id:'write', type:'function',
      function:{name:'write_file', arguments:JSON.stringify({path:'answer.txt', content:'after\n'})}}]};
    const frame = {choices:[{delta, finish_reason:edited ? 'stop' : 'tool_calls'}]};
    return new Response('data: ' + JSON.stringify(frame) + '\n\ndata: [DONE]\n\n',
      {headers:{'content-type':'text/event-stream'}});
  };
  const copies = [], urls = [], events = [];
  const options = {wasm, terminal, fetch, workspace:'/project', stateDir:'/profile', model:'fixture', apiKey:'fixture', permissionMode:'full-access',
    env:{NO_COLOR:'1'},
    clipboard:{async writeText(text) {
      copies.push(text);
      if (copies.length === 1) throw new Error('fixture clipboard denied');
    }},
    async openUrl(url) { urls.push(url); return true; },
    onEvent(event) { events.push(event); },
  };
  const term = await createGxTerminal(options);
  try {
    await term.interactive;
    if (!drained || !screen.includes('gx')) throw new Error('composer missing at interactive readiness: ' + screen);
    terminal.cols = 60;
    handlers.get('resize')();
    term.write('remove me\x1b[97;9u\x1b[120;9u\x1b[120;9uhellx\x7fo\r');
    await Promise.race([answer, term.exited.then(() => { throw new Error('terminal exited before model answer'); })]);
    if (!JSON.stringify(prompt).includes('hello')) throw new Error('composer edit missing from prompt');
    if (decoder.decode(globalThis.fs.snapshot()['/project/answer.txt']) !== 'after\n') throw new Error('file edit failed');
    term.write('/theme fx\r/copy\r/feedback\r/diff\r/undo\r');
    await Promise.race([undone, term.exited.then(() => { throw new Error('terminal exited before undo'); })]);
    if (!screen.includes('-before') || !screen.includes('+after') ||
        decoder.decode(globalThis.fs.snapshot()['/project/answer.txt']) !== 'before\n') {
      throw new Error('terminal could not review and undo the edit');
    }
    if (JSON.stringify(copies) !== JSON.stringify(['remove me', 'remove me', 'fixture answer']) || urls.length !== 1 ||
        urls[0] !== 'https://github.com/skanga/gx/issues/new' || !screen.includes('Copied to clipboard.') ||
        !events.some(e => e.type === 'clipboard.copy_error' && e.error?.message === 'fixture clipboard denied') ||
        !events.some(e => e.type === 'clipboard.copy' && e.length === 'fixture answer'.length)) {
      throw new Error('browser host did not receive the clipboard text or feedback URL');
    }
    if (!screen.includes('NO_COLOR is set')) throw new Error('terminal environment was not applied');
    handlers.get('data')('/versio');
    handlers.get('key')('n\r');
    term.write('Start a long reply\r');
    await partial;
    term.write('\x03');
    await interrupted;
    term.write('/quit\r');
    if (await term.exited !== 0 || handlers.size || !screen.includes('gx> /version')) throw new Error('browser terminal command failed: ' + screen);
    if (screen.includes('Could not save prompt history') ||
        !Object.entries(globalThis.fs.snapshot()).some(([path, bytes]) =>
          path.startsWith('/profile/') && bytes && new TextDecoder().decode(bytes).includes('"hello"'))) {
      throw new Error('terminal did not save the edited prompt in profile history');
    }
    const saved = globalThis.fs.snapshot();
    const journal = Object.keys(saved).find(path => path.startsWith('/profile/sessions/') && path.endsWith('.json'));
    if (!journal) throw new Error('terminal did not save the session');
    const sessionId = journal.split('/').pop().slice(0, -5);
    globalThis.fs = createWorkspaceFS(saved, {writable:true});
    screen = '';
    let openingLink;
    const pendingLink = new Promise(resolve => { openingLink = resolve; });
    const next = await createGxTerminal({...options, env:{}, openUrl() {
      openingLink();
      return new Promise(() => {});
    }});
    await next.interactive;
    const history = decoder.decode(saved['/profile/history.jsonl']).trimEnd().split('\n');
    const lastPrompt = JSON.parse(history.at(-1)).text;
    next.write('\x1b[A\x15/resume ' + sessionId + '\r/theme fx\r/copy\rContinue the task\r');
    await Promise.race([resumed, next.exited.then(() => { throw new Error('terminal exited before resumed reply'); })]);
    next.write('/feedback\r');
    await pendingLink;
    if (screen.includes('Could not load prompt history') || !screen.includes('gx> ' + lastPrompt) ||
        !screen.includes('* session resumed: hello') || copies.length !== 4 || copies[3] !== 'fixture answer' ||
        !screen.includes('assistant> partial answer') || !screen.includes('Cancelled · What can gx do differently?') ||
        !resumedHistory.some(m => m.role === 'assistant' && JSON.stringify(m.content).includes('partial answer')) ||
        screen.includes('NO_COLOR is set')) {
      throw new Error('reopened terminal did not restore the reply with its own environment: ' + screen);
    }
    next.abort();
    if (await next.exited !== 130 || handlers.size) throw new Error('terminal abort left active subscriptions');

    globalThis.fs = createWorkspaceFS({'/project':null});
    const ephemeral = await createGxTerminal(options);
    await ephemeral.interactive;
    ephemeral.write('/quit\r');
    if (await ephemeral.exited !== 0 || Object.keys(globalThis.fs.snapshot()).length !== 1) {
      throw new Error('read-only workspace could not run an ephemeral session');
    }
  } finally { term.abort(); }
}
