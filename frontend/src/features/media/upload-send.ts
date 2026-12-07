/** An answer of `POST /api/photos`, whatever its status. */
export type UploadResponse = { status: number; body: unknown };

/** The connection broke, timed out or was aborted before an answer. */
export class UploadInterrupted extends Error {}

type UploadRequest = (input: {
  url: string;
  headers: Record<string, string>;
  data: Blob;
  filename: string;
  /** Bytes of the request body sent so far. */
  onSent: (bytes: number) => void;
}) => { response: Promise<UploadResponse>; abort: () => void };

/** One multipart request through XMLHttpRequest, which reports its progress. */
const browserRequest: UploadRequest = ({
  url,
  headers,
  data,
  filename,
  onSent,
}) => {
  const request = new XMLHttpRequest();
  const response = new Promise<UploadResponse>((resolve, reject) => {
    request.open("POST", url);
    for (const [name, value] of Object.entries(headers))
      request.setRequestHeader(name, value);
    request.timeout = 600000;
    request.upload.onprogress = (event) => onSent(event.loaded);
    request.onload = () => {
      try {
        resolve({
          status: request.status,
          body: JSON.parse(request.responseText),
        });
      } catch (error) {
        reject(error);
      }
    };
    const interrupted = () => reject(new UploadInterrupted());
    request.onerror = interrupted;
    request.ontimeout = interrupted;
    request.onabort = interrupted;
    const form = new FormData();
    form.append("file", data, filename);
    request.send(form);
  });
  return { response, abort: () => request.abort() };
};

function field(body: unknown, name: string): unknown {
  return body && typeof body === "object" && name in body
    ? (body as Record<string, unknown>)[name]
    : undefined;
}

/**
 * Sends a file to `url`: in one request up to `chunkBytes`, otherwise in
 * requests of that size, each saying where its bytes start and how many the
 * file has. The server answers every chunk but the last with the offset it
 * reached, and a chunk that starts elsewhere with the offset it stands at, so
 * a transfer that broke off resumes from `startAt` or wherever the server is.
 * The response is the answer that settles the file: its job, or a refusal.
 */
export function sendUpload({
  file,
  url,
  headers,
  chunkBytes,
  startAt = 0,
  onProgress,
  onOffset = () => {},
  request = browserRequest,
}: {
  file: File;
  url: string;
  headers: Record<string, string>;
  chunkBytes: number;
  /** Where an earlier attempt of this file stopped. */
  startAt?: number;
  /** The part of the file sent, from 0 to 1. */
  onProgress: (fraction: number) => void;
  /** Each offset the server confirms. */
  onOffset?: (offset: number) => void;
  request?: UploadRequest;
}): { response: Promise<UploadResponse>; abort: () => void } {
  let current: { abort: () => void } | null = null;
  let aborted = false;

  async function sendChunks() {
    let offset = startAt;
    // The server may correct the offset; twice in a row means no progress.
    let corrections = 0;
    for (;;) {
      if (aborted) throw new UploadInterrupted();
      const from = offset;
      const data = file.slice(from, from + chunkBytes);
      const sending = request({
        url,
        headers: {
          ...headers,
          "X-Upload-Offset": String(from),
          "X-Upload-Size": String(file.size),
        },
        data,
        filename: file.name,
        onSent: (bytes) =>
          onProgress((from + Math.min(data.size, bytes)) / file.size),
      });
      current = sending;
      const answer = await sending.response;
      const reached = field(answer.body, "offset");
      const valid =
        typeof reached === "number" &&
        Number.isInteger(reached) &&
        reached >= 0 &&
        reached < file.size;
      if (answer.status === 200 && valid && reached > from) {
        corrections = 0;
      } else if (
        answer.status === 409 &&
        field(answer.body, "code") === "upload_offset_mismatch" &&
        valid &&
        reached !== from &&
        corrections < 2
      ) {
        corrections++;
      } else {
        return answer;
      }
      offset = reached;
      onOffset(offset);
    }
  }

  function sendWhole() {
    const sending = request({
      url,
      headers,
      data: file,
      filename: file.name,
      onSent: (bytes) => onProgress(Math.min(file.size, bytes) / file.size),
    });
    current = sending;
    return sending.response;
  }

  return {
    response: file.size > chunkBytes ? sendChunks() : sendWhole(),
    abort() {
      aborted = true;
      current?.abort();
    },
  };
}
