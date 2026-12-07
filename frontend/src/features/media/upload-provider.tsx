"use client";

import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import {
  api,
  errorMessage,
  responseCode,
  responseError,
  returnToInvitation,
  returnToWelcome,
} from "@/lib/api";
import { useI18n } from "@/lib/i18n-context";
import { useRealtimeResource } from "@/lib/use-realtime-resource";
import { uploadProblem } from "./upload-validation";
import { sendUpload, UploadInterrupted } from "./upload-send";
import { createUploadPreviews } from "./upload-previews";
import {
  dismissalLimit,
  restoreUploadDismissals,
  storeUploadDismissals,
} from "./upload-dismissals";
import {
  uploadSchema,
  uploadsSchema,
  type UploadJob,
  type UploadLimits,
  type Photo,
} from "./contracts";

export type UploadDestination = {
  categoryId: number | null;
  welcomeRevision: number | null;
  welcomeWidgetIndex: number | null;
};

/**
 * The files one browser tab keeps waiting, being sent or being prepared. It
 * sends two at a time, so a large selection simply waits its turn.
 */
const queueCapacity = 500;

/** How long a file waits for room in the server's queue before asking again. */
const fullQueueDelay = 15000;

export type Transfer = UploadDestination & {
  clientUploadId: string;
  file: File;
  /** The largest request for this file; a bigger file goes in several. */
  chunkBytes: number;
  status: "queued" | "uploading" | "error";
  progress: number;
  error?: string;
  retryable: boolean;
};

type UploadContextValue = {
  transfers: Transfer[];
  jobs: UploadJob[];
  error: string | null;
  refresh: () => Promise<void>;
  addFiles: (
    files: File[],
    limits: UploadLimits,
    destination: UploadDestination,
  ) => boolean;
  retryTransfer: (id: string) => void;
  retryJob: (job: UploadJob) => void;
  canRetryJob: (job: UploadJob) => boolean;
  previewUrl: (id: string) => string | undefined;
  dismiss: (id: string) => void;
};

type CompletedUploads = {
  completed: Photo[];
  forgetPhoto: (id: number) => void;
};

// The queue changes with every progress step. Completed media sit in their own
// context so the gallery renders again only when a file becomes ready.
const UploadContext = createContext<UploadContextValue | null>(null);
const CompletedUploadsContext = createContext<CompletedUploads | null>(null);

function newUploadId() {
  if (crypto.randomUUID) return crypto.randomUUID();
  // Local HTTP deployments can use getRandomValues without a secure context.
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  bytes[6] = (bytes[6] & 15) | 64;
  bytes[8] = (bytes[8] & 63) | 128;
  const hex = Array.from(bytes, (value) =>
    value.toString(16).padStart(2, "0"),
  ).join("");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

export function UploadProvider({
  children,
  welcomeRevision = null,
}: {
  children: ReactNode;
  welcomeRevision?: number | null;
}) {
  const { locale, t } = useI18n();
  const [transfers, setTransfers] = useState<Transfer[]>([]);
  const [jobs, setJobs] = useState<UploadJob[]>([]);
  const [completed, setCompleted] = useState<Photo[]>([]);
  const [hidden, setHidden] = useState<string[]>([]);
  const [error, setError] = useState<string | null>(null);
  const requests = useRef(new Map<string, { abort: () => void }>());
  // Where the server stands for files sent in chunks, to resume after a failure.
  const offsets = useRef(new Map<string, number>());
  // The chunk size of the last selection, for a file sent again after a
  // failed preparation.
  const chunkBytes = useRef(Number.MAX_SAFE_INTEGER);
  // The server's queue had no room: nothing more is sent until one of this
  // guest's uploads changes state, or the timer asks again.
  const queueFull = useRef(false);
  const queueFullTimer = useRef<number | undefined>(undefined);
  // The uploads this tab queued. The server lists only a guest's latest
  // finished files, so those of a large batch are kept as last seen.
  const own = useRef(new Set<string>());
  const files = useRef(new Map<string, File>());
  const [previews] = useState(createUploadPreviews);
  const dismissed = useRef<string[]>([]);
  const mounted = useRef(true);
  const {
    connectionFailed,
    refresh: refreshQueue,
    retry: retryQueue,
  } = useRealtimeResource({
    topic: "uploads",
    restartKey: welcomeRevision,
    async read(signal) {
      const data = await api("/uploads", uploadsSchema, { signal });
      signal.throwIfAborted();
      const items =
        welcomeRevision === null
          ? data.items
          : data.items.filter((job) => job.welcomeRevision === welcomeRevision);
      const accepted = new Set(items.map((job) => job.clientUploadId));
      // The queue can confirm acceptance before the original HTTP response.
      // Keep its XHR alive, but show only the durable job, including failures.
      setTransfers((previous) =>
        previous.filter((item) => !accepted.has(item.clientUploadId)),
      );
      const listed = new Set(items.map((job) => job.clientUploadId));
      const newest = items.reduce((id, job) => Math.max(id, job.id), 0);
      // Of this tab's files the answer does not list, keep the finished ones,
      // which the server stops listing, and those accepted after it was read.
      setJobs((previous) => [
        ...items,
        ...previous.filter(
          (job) =>
            !listed.has(job.clientUploadId) &&
            own.current.has(job.clientUploadId) &&
            (job.status === "ready" ||
              job.status === "failed" ||
              job.id > newest),
        ),
      ]);
      // A finished file may have made room in the server's queue.
      queueFull.current = false;
      setHidden(dismissed.current);
      rememberCompleted(items, true);
      setError(null);
      for (const job of data.items)
        if (job.status === "ready") files.current.delete(job.clientUploadId);
    },
    onError: (err) => setError(errorMessage(err, t)),
  });

  function rememberCompleted(items: UploadJob[], replace = false) {
    const ready = items.flatMap((job) =>
      job.status === "ready" && job.photo ? [job.photo] : [],
    );
    if (ready.length || replace) {
      setCompleted((previous) => {
        const candidates = [...(replace ? [] : previous), ...ready];
        const photosById = new Map(
          candidates.map((photo) => [photo.id, photo]),
        );
        const newestFirst = [...photosById.values()]
          .sort((a, b) => b.id - a.id)
          .slice(0, 150);
        const unchanged =
          newestFirst.length === previous.length &&
          newestFirst.every((photo, index) => photo.id === previous[index].id);
        return unchanged ? previous : newestFirst;
      });
    }
  }

  useEffect(() => {
    mounted.current = true;
    dismissed.current = restoreUploadDismissals();
    const active = requests.current;
    const retryFiles = files.current;
    return () => {
      mounted.current = false;
      window.clearTimeout(queueFullTimer.current);
      active.forEach((request) => request.abort());
      retryFiles.clear();
      previews.clear();
    };
  }, [previews]);

  const transmitting = transfers.some((item) => item.status !== "error");
  useEffect(() => {
    if (!transmitting) return;
    const beforeUnload = (event: BeforeUnloadEvent) => {
      event.preventDefault();
      event.returnValue = "";
    };
    window.addEventListener("beforeunload", beforeUnload);
    return () => window.removeEventListener("beforeunload", beforeUnload);
  }, [transmitting]);

  // Layout ownership keeps file transfers alive when the guest changes tabs.
  useEffect(() => {
    const pending = queueFull.current
      ? []
      : transfers
          .filter(
            (item) =>
              item.status === "queued" &&
              !requests.current.has(item.clientUploadId),
          )
          .slice(0, Math.max(0, 2 - requests.current.size));
    for (const item of pending) {
      const id = item.clientUploadId;
      const update = (changes: Partial<Transfer>) => {
        if (mounted.current)
          setTransfers((items) =>
            items.map((entry) =>
              entry.clientUploadId === id ? { ...entry, ...changes } : entry,
            ),
          );
      };
      update({ status: "uploading" });
      const headers: Record<string, string> = {
        "X-Requested-With": "birthday-party",
        // The same key names a file across its chunks, and recovers an
        // accepted upload if its response was lost.
        "X-Upload-ID": id,
      };
      if (item.welcomeRevision !== null)
        headers["X-Welcome-Revision"] = String(item.welcomeRevision);
      if (item.welcomeWidgetIndex !== null)
        headers["X-Welcome-Widget-Index"] = String(item.welcomeWidgetIndex);
      let reported = 0;
      const sending = sendUpload({
        file: item.file,
        url:
          item.welcomeRevision === null && item.categoryId !== null
            ? `/api/photos?categoryId=${item.categoryId}`
            : "/api/photos",
        headers,
        chunkBytes: item.chunkBytes,
        startAt: offsets.current.get(id),
        onOffset: (offset) => offsets.current.set(id, offset),
        onProgress(fraction) {
          const progress = Math.round(fraction * 100);
          // Browsers report progress far more often than the percentage changes.
          if (progress === reported) return;
          reported = progress;
          update({ progress });
        },
      });
      requests.current.set(id, sending);
      sending.response.then(
        ({ status, body }) => {
          requests.current.delete(id);
          if (!mounted.current) return;
          try {
            if (status === 401) {
              returnToInvitation();
              return;
            }
            if (status === 423) {
              returnToWelcome();
              return;
            }
            if (status === 409 && responseCode(body) === "upload_queue_full") {
              // The server prepares files slower than they arrive: sending
              // pauses until one is ready, or asks again after a while.
              queueFull.current = true;
              window.clearTimeout(queueFullTimer.current);
              queueFullTimer.current = window.setTimeout(() => {
                queueFull.current = false;
                if (mounted.current) setTransfers((items) => [...items]);
              }, fullQueueDelay);
              update({ status: "queued", progress: 0 });
              return;
            }
            if (status < 200 || status >= 300) {
              update({ status: "error", error: responseError(body, t) });
              return;
            }
            const job = uploadSchema.parse(body);
            offsets.current.delete(id);
            rememberCompleted([job]);
            setTransfers((items) =>
              items.filter((entry) => entry.clientUploadId !== id),
            );
            setJobs((items) => [
              job,
              ...items.filter((entry) => entry.id !== job.id),
            ]);
            if (job.status === "ready")
              files.current.delete(job.clientUploadId);
            void refreshQueue();
          } catch (err) {
            update({ status: "error", error: errorMessage(err, t) });
          }
        },
        (err: unknown) => {
          requests.current.delete(id);
          update({
            status: "error",
            error:
              err instanceof UploadInterrupted
                ? t("photos.interrupted")
                : errorMessage(err, t),
          });
        },
      );
    }
  }, [transfers, t, refreshQueue]);

  function addFiles(
    selected: File[],
    limits: UploadLimits,
    destination: UploadDestination,
  ) {
    const active = jobs.filter(
      (job) => job.status === "queued" || job.status === "processing",
    ).length;
    const available = Math.max(0, queueCapacity - transfers.length - active);
    const numbers = new Intl.NumberFormat(locale);
    chunkBytes.current = limits.chunkBytes;
    const next = selected.slice(0, available).map((file): Transfer => {
      const problem = uploadProblem(file, limits);
      const clientUploadId = newUploadId();
      own.current.add(clientUploadId);
      if (!problem) {
        files.current.set(clientUploadId, file);
        previews.remember(clientUploadId, file);
      }
      return {
        ...destination,
        clientUploadId,
        file,
        chunkBytes: limits.chunkBytes,
        status: problem ? "error" : "queued",
        progress: 0,
        retryable: !problem,
        error: problem
          ? t(`errors.${problem}`, {
              size: numbers.format(
                (problem === "upload_video_size"
                  ? limits.videoBytes
                  : limits.imageBytes) /
                  (1024 * 1024),
              ),
            })
          : undefined,
      };
    });
    // Keep at most one queue's worth of originals for processing retries.
    while (files.current.size > queueCapacity) {
      const oldest = files.current.keys().next().value!;
      files.current.delete(oldest);
      previews.release(oldest);
    }
    setTransfers((items) => [...items, ...next]);
    return selected.length > available;
  }

  function dismiss(id: string) {
    const terminal = jobs.some(
      (job) =>
        job.clientUploadId === id &&
        (job.status === "ready" || job.status === "failed"),
    );
    if (requests.current.has(id) && !terminal) return;
    dismissed.current = [
      ...dismissed.current.filter((item) => item !== id),
      id,
    ].slice(-dismissalLimit);
    storeUploadDismissals(dismissed.current);
    setHidden(dismissed.current);
    files.current.delete(id);
    offsets.current.delete(id);
    own.current.delete(id);
    previews.release(id);
    setTransfers((items) => items.filter((item) => item.clientUploadId !== id));
    setJobs((items) => items.filter((job) => job.clientUploadId !== id));
  }
  function retryTransfer(id: string) {
    setTransfers((items) =>
      items.map((item) =>
        item.clientUploadId === id
          ? { ...item, status: "queued", progress: 0, error: undefined }
          : item,
      ),
    );
  }
  function retryJob(job: UploadJob) {
    const file = files.current.get(job.clientUploadId);
    if (!file || job.status !== "failed") return;
    const clientUploadId = newUploadId();
    own.current.add(clientUploadId);
    files.current.set(clientUploadId, file);
    dismiss(job.clientUploadId);
    previews.remember(clientUploadId, file);
    setTransfers((items) => [
      ...items,
      {
        clientUploadId,
        file,
        chunkBytes: chunkBytes.current,
        categoryId: job.categoryId,
        welcomeRevision: job.welcomeRevision,
        welcomeWidgetIndex: job.welcomeWidgetIndex,
        status: "queued",
        progress: 0,
        retryable: true,
      },
    ]);
  }
  const forgetPhoto = useCallback((id: number) => {
    setCompleted((items) => items.filter((photo) => photo.id !== id));
    setJobs((items) =>
      items.map((job) =>
        job.status === "ready" && job.photo?.id === id
          ? { ...job, photo: null }
          : job,
      ),
    );
  }, []);
  const completedUploads = useMemo(
    () => ({ completed, forgetPhoto }),
    [completed, forgetPhoto],
  );
  return (
    <CompletedUploadsContext value={completedUploads}>
      <UploadContext
        value={{
          transfers,
          refresh: retryQueue,
          error:
            error ?? (connectionFailed ? t("common.connectionFailed") : null),
          addFiles,
          retryTransfer,
          retryJob,
          canRetryJob: (job) =>
            job.status === "failed" && files.current.has(job.clientUploadId),
          previewUrl: previews.get,
          dismiss,
          jobs: jobs.filter((job) => !hidden.includes(job.clientUploadId)),
        }}
      >
        {children}
      </UploadContext>
    </CompletedUploadsContext>
  );
}

/** The upload queue: it changes with every transfer progress step. */
export function useUploads() {
  const context = useContext(UploadContext);
  if (!context) throw new Error("UploadProvider is required.");
  return context;
}

/** Media that became ready in this session, unaffected by transfer progress. */
export function useCompletedUploads() {
  const context = useContext(CompletedUploadsContext);
  if (!context) throw new Error("UploadProvider is required.");
  return context;
}
