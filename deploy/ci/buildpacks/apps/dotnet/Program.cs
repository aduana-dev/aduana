var app = WebApplication.CreateBuilder(args).Build();
app.MapGet("/", () => "hello from dotnet\n");
app.Run($"http://0.0.0.0:{Environment.GetEnvironmentVariable("PORT")}");
