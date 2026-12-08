<script lang="ts" module>
  import { wallTime } from "#lib/format.ts";
  import { scheduleInfo, WEEKDAYS } from "#lib/backups.ts";

  /** A backup's schedule as one value: when, then the time of day. */
  export function formatSchedule(cron: string): string {
    const s = scheduleInfo(cron);
    switch (s.kind) {
      case "manual":
        return "Manual";
      case "daily":
        return `Daily · ${wallTime(s.time)}`;
      case "weekly":
        return `${WEEKDAYS[s.weekday]}s · ${wallTime(s.time)}`;
      case "weekdays":
        return `Weekdays · ${wallTime(s.time)}`;
      case "weekends":
        return `Weekends · ${wallTime(s.time)}`;
      case "days":
        return `${s.weekdays.map((d) => WEEKDAYS[d]!.slice(0, 3)).join(", ")} · ${wallTime(s.time)}`;
      case "hourly":
        return s.minute === 0 ? "Hourly" : `Hourly · :${String(s.minute).padStart(2, "0")}`;
      case "every_hours":
        return `Every ${s.hours} hours`;
      case "monthly":
        return `Day ${s.day} of the month · ${wallTime(s.time)}`;
      case "raw":
        return s.cron;
    }
  }
</script>

<script lang="ts">
  interface Props {
    cron: string;
  }
  let { cron }: Props = $props();
</script>

{formatSchedule(cron)}
