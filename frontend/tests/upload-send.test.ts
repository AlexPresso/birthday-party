import test from "node:test";
import assert from "node:assert/strict";
import {
  sendUpload,
  UploadInterrupted,
  type UploadResponse,
} from "../src/features/media/upload-send.ts";

type Sent = { headers: Record<string, string>; bytes: string; name: string };

/** A server that keeps what it receives and answers like `/api/photos`. */
function server(answer: (sent: Sent, held: string) => UploadResponse | Error) {
  const requests: Sent[] = [];
  let held = "";
  return {
    requests,
    held: () => held,
    request({
      headers,
      data,
      filename,
      onSent,
    }: {
      headers: Record<string, string>;
      data: Blob;
      filename: string;
      onSent: (bytes: number) => void;
    }) {
      const response = data.text().then((bytes) => {
        const sent = { headers, bytes, name: filename };
        requests.push(sent);
        // The body carries multipart framing on top of the file's bytes.
        onSent(bytes.length + 200);
        const result = answer(sent, held);
        if (result instanceof Error) throw result;
        if (result.status === 200 || result.status === 202) held += bytes;
        return result;
      });
      return { response, abort() {} };
    },
  };
}

const chunked = (sent: Sent, held: string): UploadResponse => {
  const offset = Number(sent.headers["X-Upload-Offset"]);
  const total = Number(sent.headers["X-Upload-Size"]);
  if (offset !== held.length)
    return {
      status: 409,
      body: { code: "upload_offset_mismatch", offset: held.length },
    };
  return offset + sent.bytes.length === total
    ? { status: 202, body: { id: 7 } }
    : { status: 200, body: { offset: offset + sent.bytes.length } };
};

const file = new File(["abcdefghij"], "clip.mp4", { type: "video/mp4" });

test("a file within the chunk size goes in one request without chunk headers", async () => {
  const api = server(() => ({ status: 202, body: { id: 1 } }));
  const progress: number[] = [];
  const result = await sendUpload({
    file,
    url: "/api/photos",
    headers: { "X-Upload-ID": "one" },
    chunkBytes: 10,
    onProgress: (fraction) => progress.push(fraction),
    request: api.request,
  }).response;
  assert.deepEqual(result, { status: 202, body: { id: 1 } });
  assert.deepEqual(api.requests, [
    {
      headers: { "X-Upload-ID": "one" },
      bytes: "abcdefghij",
      name: "clip.mp4",
    },
  ]);
  // Framing bytes never push the progress past the whole file.
  assert.deepEqual(progress, [1]);
});

test("a larger file goes in chunks that say where they start and how large the file is", async () => {
  const api = server(chunked);
  const progress: number[] = [];
  const offsets: number[] = [];
  const result = await sendUpload({
    file,
    url: "/api/photos",
    headers: { "X-Upload-ID": "one" },
    chunkBytes: 4,
    onProgress: (fraction) => progress.push(fraction),
    onOffset: (offset) => offsets.push(offset),
    request: api.request,
  }).response;
  assert.equal(result.status, 202);
  assert.equal(api.held(), "abcdefghij");
  assert.deepEqual(
    api.requests.map((sent) => [
      sent.bytes,
      sent.headers["X-Upload-Offset"],
      sent.headers["X-Upload-Size"],
      sent.headers["X-Upload-ID"],
      sent.name,
    ]),
    [
      ["abcd", "0", "10", "one", "clip.mp4"],
      ["efgh", "4", "10", "one", "clip.mp4"],
      ["ij", "8", "10", "one", "clip.mp4"],
    ],
  );
  assert.deepEqual(progress, [0.4, 0.8, 1]);
  assert.deepEqual(offsets, [4, 8]);
});

test("a transfer resumes from where the server stands", async () => {
  // The server already holds six bytes; the browser remembers only four.
  let held = "abcdef";
  const api = server((sent) => {
    const result = chunked(sent, held);
    if (result.status !== 409) held += sent.bytes;
    return result;
  });
  const result = await sendUpload({
    file,
    url: "/api/photos",
    headers: {},
    chunkBytes: 4,
    startAt: 4,
    onProgress() {},
    request: api.request,
  }).response;
  assert.equal(result.status, 202);
  assert.equal(held, "abcdefghij");
  assert.deepEqual(
    api.requests.map((sent) => sent.headers["X-Upload-Offset"]),
    ["4", "6"],
  );
});

test("a refusal or an unusable offset ends the transfer with that answer", async () => {
  const refused = server(() => ({
    status: 413,
    body: { code: "video_too_large" },
  }));
  const first = await sendUpload({
    file,
    url: "/api/photos",
    headers: {},
    chunkBytes: 4,
    onProgress() {},
    request: refused.request,
  }).response;
  assert.equal(first.status, 413);
  assert.equal(refused.requests.length, 1);

  // A server that keeps correcting the offset is not followed for ever.
  let turn = 0;
  const confused = server(() => ({
    status: 409,
    body: { code: "upload_offset_mismatch", offset: ++turn },
  }));
  const second = await sendUpload({
    file,
    url: "/api/photos",
    headers: {},
    chunkBytes: 4,
    onProgress() {},
    request: confused.request,
  }).response;
  assert.equal(second.status, 409);
  assert.equal(confused.requests.length, 3);

  for (const offset of [0, 10, 11, -1, 1.5, "4", undefined]) {
    const stuck = server(() => ({ status: 200, body: { offset } }));
    const answer = await sendUpload({
      file,
      url: "/api/photos",
      headers: {},
      chunkBytes: 4,
      onProgress() {},
      request: stuck.request,
    }).response;
    assert.equal(answer.status, 200);
    assert.equal(stuck.requests.length, 1, `offset ${String(offset)}`);
  }
});

test("a broken connection or an abort interrupts the transfer", async () => {
  const broken = server((sent) =>
    sent.headers["X-Upload-Offset"] === "4"
      ? new UploadInterrupted()
      : chunked(sent, sent.headers["X-Upload-Offset"] === "0" ? "" : "abcd"),
  );
  const offsets: number[] = [];
  await assert.rejects(
    sendUpload({
      file,
      url: "/api/photos",
      headers: {},
      chunkBytes: 4,
      onProgress() {},
      onOffset: (offset) => offsets.push(offset),
      request: broken.request,
    }).response,
    UploadInterrupted,
  );
  // The confirmed offset is what a retry starts from.
  assert.deepEqual(offsets, [4]);

  const api = server(chunked);
  const sending = sendUpload({
    file,
    url: "/api/photos",
    headers: {},
    chunkBytes: 4,
    onProgress() {},
    request: api.request,
  });
  sending.abort();
  await assert.rejects(sending.response, UploadInterrupted);
  assert.equal(api.requests.length <= 1, true);
});
