// OfficialRouter: a thin host around the official Beckhoff AmsTcpIpRouter
// (TwinCAT.Ads.TcpRouter 7.0.453), used to verify the Go stack's plain
// compatibility against the official router.
//
//	officialrouter <netId> <tcpPort> <loopbackPort> [remoteNetId remoteAddress]...
//
// The router listens on <tcpPort> for external (remote-router) traffic and on
// 127.0.0.1:<loopbackPort> for same-machine clients/servers, which the router
// treats as internal. Same-machine peers should connect to <loopbackPort>.
// Optional remoteNetId/remoteAddress pairs are added as remote routes.
// Prints ROUTER-READY once started. The official package has no ADS Secure
// support, so this exercises plain AMS/TCP only.
using System.Net;
using TwinCAT.Ads;
using TwinCAT.Ads.Configuration;
using TwinCAT.Ads.TcpRouter;

if (args.Length < 3)
{
	await Console.Error.WriteLineAsync("usage: OfficialRouter <netId> <tcpPort> <loopbackPort> [remoteNetId remoteAddress]...");
	return 1;
}

var netId = new AmsNetId(args[0]);
var tcpPort = int.Parse(args[1]);
var loopbackPort = int.Parse(args[2]);

using var cts = new CancellationTokenSource();
Console.CancelKeyPress += (_, e) => { e.Cancel = true; cts.Cancel(); };

// 48899: the standard AMS/UDP discovery port (AmsConfiguration is not part
// of the TcpRouter-only package reference).
var router = new AmsTcpIpRouter(netId, tcpPort, IPAddress.Loopback, loopbackPort,
	(IPAddress[])null!, 48899, null);

for (int i = 3; i+1 < args.Length; i += 2)
{
	var routeNetId = new AmsNetId(args[i]);
	var routeAddr = args[i + 1];
	if (!router.TryAddRoute(new Route("remote" + i, routeNetId, routeAddr)))
	{
		await Console.Error.WriteLineAsync($"failed to add route {routeNetId} {routeAddr}");
		return 1;
	}
}

// StartAsync awaits the receive loops, so it never returns while the
// router is up: fire-and-forget and poll RouterStatus instead.
_ = Task.Run(async () =>
{
	try
	{
		await router.StartAsync(cts.Token);
	}
	catch (OperationCanceledException)
	{
	}
});

var deadline = DateTime.UtcNow.AddSeconds(15);
while (router.RouterStatus != RouterStatus.Started && DateTime.UtcNow < deadline)
{
	await Task.Delay(100, cts.Token);
}
if (router.RouterStatus != RouterStatus.Started)
{
	await Console.Error.WriteLineAsync($"router not started (status {router.RouterStatus})");
	return 1;
}

Console.Out.WriteLine("ROUTER-READY");
Console.Out.Flush();

await Task.Delay(Timeout.Infinite, cts.Token);
return 0;
