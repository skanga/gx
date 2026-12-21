// Adapt a host Fetch response to the incremental reads requested by Go.
export function createHostFetch(hostFetch, runtimeSignal, interruptible) {
  return async function fetchResponse(url, method, rawHeaders, body, requestSignal) {
    const signal = AbortSignal.any([runtimeSignal, requestSignal]);
    signal.throwIfAborted();
    const headers = new Headers();
    for (const [name, values] of Object.entries(JSON.parse(rawHeaders) ?? {})) {
      for (const value of values) headers.append(name, value);
    }
    const fetching = Promise.resolve(hostFetch(url, {
      method, headers, body, signal, credentials:'omit', redirect:'error',
    })).then(response => {
      if (signal.aborted) {
        response.body?.cancel().catch(() => {});
        signal.throwIfAborted();
      }
      return response;
    });
    const response = await interruptible(fetching, signal);
    const responseHeaders = JSON.stringify([...response.headers]);
    const reader = response.body?.getReader();
    let pending, closed = false;
    const close = () => {
      if (closed) return;
      closed = true;
      signal.removeEventListener('abort', close);
      reader?.cancel().catch(() => {});
      reader?.releaseLock();
    };
    signal.addEventListener('abort', close, {once:true});
    if (signal.aborted) {
      close();
      signal.throwIfAborted();
    }
    return {
      status:response.status, headers:responseHeaders, close,
      async read(size) {
        signal.throwIfAborted();
        while (!pending?.length) {
          if (!reader) return null;
          const {value, done} = await interruptible(reader.read(), signal);
          if (done) return null;
          pending = value;
        }
        const part = pending.subarray(0, size);
        pending = pending.subarray(part.length);
        return part;
      },
    };
  };
}
