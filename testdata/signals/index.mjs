export const Signals = async () => {
  const attempts = []
  return {
    async event({ event, abort }) {
      abort.throwIfAborted()
      if (!event.id || !event.app_id || event.data?.text !== "hello") throw new Error("unexpected event")
      const first = !attempts.includes(event.id)
      attempts.push(event.id)
      if (first && event.data.retry) throw new Error("retry this event")
    },
    tool: {
      attempts: {
        description: "Lists event attempts in this process.",
        async execute() { return attempts.join(",") },
      },
    },
  }
}
