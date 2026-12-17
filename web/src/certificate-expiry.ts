const msPerDay = 86_400_000;

export const certificateWarningDays = 30;

export const daysLeft = (instant: Date, now = Date.now()): number => Math.floor((instant.getTime() - now) / msPerDay);

export const runsOutSoon = (instant: Date, now = Date.now()): boolean =>
  instant.getTime() - now < certificateWarningDays * msPerDay;
