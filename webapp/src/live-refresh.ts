// Live feeds hand view refreshes to this owner instead of awaiting them. The
// stream then advances its cursor as soon as a page is accepted, so a slow,
// oversized or invalid view read stays on that view and never disconnects or
// replays the feed. Requests that arrive while a refresh runs are merged and
// run once afterwards; a reconnect backlog therefore becomes one refresh. `gap`
// also spaces the starts of refreshes in a long run of requests: the first still
// starts after `delay`, and those that follow share one read per gap.
export class CoalescedRefresh<T> {
  private pending: T | undefined;
  private running = false;
  private timer: ReturnType<typeof setTimeout> | undefined;
  private settled: Promise<void> = Promise.resolve();
  private finish: (() => void) | undefined;
  private started = -Infinity;

  constructor(
    private readonly merge: (pending: T | undefined, next: T) => T,
    private readonly run: (value: T, signal: AbortSignal) => Promise<void>,
    private readonly failure: (error: unknown) => void,
    private readonly signal: AbortSignal,
    private readonly delay = 50,
    private readonly gap = 0,
  ) {
    signal.addEventListener(
      'abort',
      () => {
        if (this.timer !== undefined) clearTimeout(this.timer);
        this.timer = undefined;
        this.pending = undefined;
        this.done();
      },
      { once: true },
    );
  }

  request(value: T): void {
    if (this.signal.aborted) return;
    this.pending = this.merge(this.pending, value);
    if (!this.finish)
      this.settled = new Promise((resolve) => {
        this.finish = resolve;
      });
    this.schedule();
  }

  // Resolves once every accepted request has been applied (or abandoned).
  idle(): Promise<void> {
    return this.settled;
  }

  private schedule(): void {
    if (this.running || this.timer !== undefined || this.signal.aborted) return;
    this.timer = setTimeout(
      () => {
        this.timer = undefined;
        void this.flush();
      },
      Math.max(this.delay, this.started + this.gap - performance.now()),
    );
  }

  private async flush(): Promise<void> {
    if (this.signal.aborted || this.pending === undefined) {
      this.done();
      return;
    }
    const value = this.pending;
    this.pending = undefined;
    this.running = true;
    this.started = performance.now();
    try {
      await this.run(value, this.signal);
    } catch (error) {
      if (!this.signal.aborted) this.failure(error);
    } finally {
      this.running = false;
    }
    if (this.pending !== undefined && !this.signal.aborted) this.schedule();
    else this.done();
  }

  private done(): void {
    const finish = this.finish;
    this.finish = undefined;
    finish?.();
  }
}
