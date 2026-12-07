import {
  test,
  expect,
  type APIRequestContext,
  type Page,
} from "@playwright/test";
import { bootstrapHost, signInGuest } from "./support/party";
import { canvasImage } from "./support/images";
import { expectHydrated } from "./support/hydration";

let host: APIRequestContext;
const mebibyte = 1024 * 1024;

test.use({ locale: "fr-CH", viewport: { width: 390, height: 844 } });

test.beforeAll(async () => {
  host = await bootstrapHost("Hôte des morceaux");
});

test.afterAll(async () => {
  await host?.dispose();
});

/**
 * A PNG of random pixels, which compresses badly: about 2.4 MiB, three chunks
 * of one and under the 3 MiB the suite allows a photo.
 */
async function noiseImage(page: Page, name: string) {
  const data = await page.evaluate(() => {
    const canvas = document.createElement("canvas");
    canvas.width = canvas.height = 900;
    const drawing = canvas.getContext("2d")!;
    const pixels = drawing.createImageData(900, 900);
    for (let index = 0; index < pixels.data.length; index++)
      pixels.data[index] = index % 4 === 3 ? 255 : Math.random() * 256;
    drawing.putImageData(pixels, 0, 0);
    return canvas.toDataURL("image/png").split(",")[1];
  });
  return { name, mimeType: "image/png", buffer: Buffer.from(data, "base64") };
}

async function openPicker(page: Page) {
  await page.goto("/photos");
  const input = page.getByLabel("Ajouter des médias", { exact: true });
  await expectHydrated(input);
  return input;
}

type Job = { status: string; photo: { url: string } | null };

async function uploads(page: Page) {
  const response = await page.request.get("/api/uploads");
  return ((await response.json()) as { items: Job[] }).items;
}

/** Runs a test with the host's chunk size set to one mebibyte. */
async function withSmallChunks(run: () => Promise<void>) {
  const original = await (await host.get("/api/admin/config")).json();
  expect(
    (
      await host.put("/api/admin/config", {
        data: { ...original, chunkSizeMB: 1 },
      })
    ).status(),
  ).toBe(200);
  try {
    await run();
  } finally {
    await host.put("/api/admin/config", { data: original });
  }
}

test("a file larger than the chunk size arrives in several requests and is published whole", async ({
  page,
}) => {
  await withSmallChunks(async () => {
    await signInGuest(host, page, "Chunk Sender");
    const input = await openPicker(page);
    const file = await noiseImage(page, "large.png");
    const size = file.buffer.length;
    expect(size).toBeGreaterThan(2 * mebibyte);
    const answers: { offset?: string; size?: string; status: number }[] = [];
    page.on("response", (response) => {
      const request = response.request();
      if (
        request.method() !== "POST" ||
        new URL(request.url()).pathname !== "/api/photos"
      )
        return;
      const headers = request.headers();
      answers.push({
        offset: headers["x-upload-offset"],
        size: headers["x-upload-size"],
        status: response.status(),
      });
    });
    await input.setInputFiles(file);
    await expect
      .poll(async () => (await uploads(page))[0]?.status, { timeout: 60_000 })
      .toBe("ready");
    const count = Math.ceil(size / mebibyte);
    expect(answers).toEqual(
      Array.from({ length: count }, (_, index) => ({
        offset: String(index * mebibyte),
        size: String(size),
        status: index === count - 1 ? 202 : 200,
      })),
    );
    const stored = await page.request.get((await uploads(page))[0].photo!.url);
    expect((await stored.body()).equals(file.buffer)).toBe(true);
  });
});

test("a chunked transfer that broke off resumes where the server stands", async ({
  page,
}) => {
  await withSmallChunks(async () => {
    await signInGuest(host, page, "Chunk Resumer");
    const input = await openPicker(page);
    const file = await noiseImage(page, "resumed.png");
    const offsets: string[] = [];
    let broken = false;
    await page.route("**/api/photos", async (route) => {
      const offset = route.request().headers()["x-upload-offset"];
      if (route.request().method() !== "POST" || offset === undefined)
        return route.continue();
      offsets.push(offset);
      // The connection drops once, on the second chunk.
      if (offset === String(mebibyte) && !broken) {
        broken = true;
        return route.abort("connectionfailed");
      }
      return route.continue();
    });
    await input.setInputFiles(file);
    const queue = page.getByRole("region", {
      name: "Envoi des médias",
      exact: true,
    });
    await expect(queue).toHaveAttribute("data-state", "error");
    await queue.getByRole("button", { name: "Réessayer", exact: true }).click();
    await expect
      .poll(async () => (await uploads(page))[0]?.status, { timeout: 60_000 })
      .toBe("ready");
    // The first chunk was sent once: the retry started from the second.
    expect(offsets.slice(0, 3)).toEqual([
      "0",
      String(mebibyte),
      String(mebibyte),
    ]);
    const stored = await page.request.get((await uploads(page))[0].photo!.url);
    expect((await stored.body()).equals(file.buffer)).toBe(true);
  });
});

test("a selection of more than twenty files is queued and sent", async ({
  page,
}) => {
  await signInGuest(host, page, "Large Selection");
  const input = await openPicker(page);
  const files = await Promise.all(
    Array.from({ length: 25 }, (_, index) =>
      canvasImage(page, {
        name: `selection-${index + 1}.png`,
        width: 120,
        height: 80,
      }),
    ),
  );
  await input.setInputFiles(files);
  await expect(page.locator(".media-picker .error-notice")).toHaveCount(0);
  await expect
    .poll(
      async () =>
        (await uploads(page)).filter((job) => job.status === "ready").length,
      { timeout: 120_000 },
    )
    .toBe(25);
});
