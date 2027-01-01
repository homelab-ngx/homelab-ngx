import { describe, expect, it } from "vitest";
import { newHost } from "./host.ts";
import { closeDemoJobProblem, listDemoJobs } from "./jobs.ts";
import { snapshotOf } from "./notifications.ts";

describe("closing a problem in the demo", () => {
  it("removes it from every count and keeps the job, marked closed", () => {
    const h = newHost();
    const before = listDemoJobs(h);
    const closed = closeDemoJobProblem(h, 7)!;
    expect(closed.problem_closed_at).toBeTruthy();
    expect(closed.problem_open).toBe(false);
    expect(snapshotOf(h).open["boot-stacks:demo"]).toBeUndefined();
    const after = listDemoJobs(h);
    expect(after.jobs).toHaveLength(before.jobs.length);
    expect(after.counts.unread_failed).toBe(before.counts.unread_failed - 1);
  });
});
