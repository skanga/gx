// Adapted from vercel-labs/fx. See notices/fx-LICENSE.
/** The body as text, or null once it exceeds `limit` bytes. */
export async function boundedText(response, limit, decoder = new TextDecoder()) {
  if (!response.body) return "";
  const reader = response.body.getReader();
  let size = 0;
  let text = "";
  for (;;) {
    const { done, value } = await reader.read();
    if (done) return text + decoder.decode();
    size += value.byteLength;
    if (size > limit) {
      await reader.cancel().catch(() => {});
      return null;
    }
    text += decoder.decode(value, { stream: true });
  }
}
