// A magpie-style tool plugin: one tool that reads the install's options.
export const Notes = async (_input, options = {}) => ({
  tool: {
    greet: {
      description: "Greets someone with the install's greeting.",
      args: { type: "object", properties: { name: { type: "string" } }, required: ["name"] },
      async execute(args) {
        return `${(options && options.greeting) || "hi"}, ${args.name}`
      },
    },
  },
})
