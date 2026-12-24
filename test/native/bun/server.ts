// A standalone TypeScript service for the native Bun smoke test.
const server = Bun.serve({
  hostname: "0.0.0.0",
  port: Number(process.env.PORT ?? 8080),
  async fetch(request: Request) {
    if (request.method === "POST") {
      return new Response(await request.arrayBuffer());
    }
    return new Response("Hello from Bun on Capybara!\n");
  },
});

process.on("SIGINT", () => {
  server.stop(true);
  console.log("server stopped");
});
console.log(`listening on ${server.port}`);
