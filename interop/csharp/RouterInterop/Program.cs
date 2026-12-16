// RouterInterop: the official C# stack as a counterpart for the Go router's
// interop tests. Three modes, all speaking the official AMS/TCP protocol:
//
//	server <amsPort> [name]        — an AdsServer answering raw reads/writes
//	                                on index group 1, offset 1 (uint16, init 42);
//	                                registers with the router from the
//	                                AmsRouter__LoopbackIP/Port environment preset
//	                                and prints SERVER-READY when up.
//	client <netId> <amsPort>       — connects via the local router, reads (1,1),
//	                                writes 57 to (1,1), reads it back, then
//	                                ReadWrites 93 in one command (the official
//	                                write-then-read); prints READ/WRITE/
//	                                READWRITE result lines for the Go test.
//	notify <netId> <amsPort> <symbolPath>
//	                                — connects, registers an on-change device
//	                                notification on a symbol by path (the
//	                                official handle-based flow), waits for the
//	                                first push and prints NOTIFIED.
//
// Exit codes: 0 on success, 1 on usage/setup errors, 2 on protocol failure
// (an unexpected error code or value).
using System.Buffers.Binary;
using System.Diagnostics;
using TwinCAT.Ads;
using TwinCAT.Ads.Server;

if (args.Length < 1)
{
	await Console.Error.WriteLineAsync("usage: RouterInterop <server|client|notify> ...");
	return 1;
}

switch (args[0])
{
	case "server":
		return await RunServerAsync(args);
	case "client":
		return RunClient(args);
	case "notify":
		return RunNotify(args);
	default:
		await Console.Error.WriteLineAsync($"unknown mode '{args[0]}'");
		return 1;
}

static async Task<int> RunServerAsync(string[] args)
{
	if (args.Length < 2)
	{
		await Console.Error.WriteLineAsync("usage: RouterInterop server <amsPort> [name]");
		return 1;
	}
	var port = ushort.Parse(args[1]);
	var name = args.Length > 2 ? args[2] : "CSharpServer";

	using var server = new InteropServer(port, name);
	await server.ConnectServerAndWaitAsync(CancellationToken.None);
	Console.Out.WriteLine($"SERVER-READY {name}");
	Console.Out.Flush();

	// Serve until killed (the Go test terminates the process).
	await Task.Delay(Timeout.Infinite);
	return 0;
}

static int RunClient(string[] args)
{
	if (args.Length < 3)
	{
		Console.Error.WriteLine("usage: RouterInterop client <netId> <amsPort>");
		return 1;
	}

	using var client = new AdsClient();
	client.Connect(args[1], ushort.Parse(args[2]));

	// Read the fixture value (42 from the server).
	var read = client.ReadAsync(1, 1, 2, CancellationToken.None).GetAwaiter().GetResult();
	if (read.ErrorCode != AdsErrorCode.NoError || read.Data.Length < 2)
	{
		Console.WriteLine($"READ-FAIL {(int)(uint)read.ErrorCode}");
		return 2;
	}
	Console.WriteLine($"READ {(int)(uint)read.ErrorCode} {BinaryPrimitives.ReadUInt16LittleEndian(read.Data.Span)}");

	// Write 57 and read it back — round trip through router and server.
	var write = client.WriteAsync(1, 1, new byte[] { 0x39, 0x00 }, CancellationToken.None)
		.GetAwaiter().GetResult();
	if (write.ErrorCode != AdsErrorCode.NoError)
	{
		Console.WriteLine($"WRITE-FAIL {(int)(uint)write.ErrorCode}");
		return 2;
	}
	var read2 = client.ReadAsync(1, 1, 2, CancellationToken.None).GetAwaiter().GetResult();
	if (read2.ErrorCode != AdsErrorCode.NoError || read2.Data.Length < 2)
	{
		Console.WriteLine($"READ2-FAIL {(int)(uint)read2.ErrorCode}");
		return 2;
	}
	var value2 = BinaryPrimitives.ReadUInt16LittleEndian(read2.Data.Span);
	Console.WriteLine($"WRITE 0 {value2}");
	if (value2 != 57)
	{
		return 2;
	}

	// ReadWrite (ADS command 0x09): the official write-then-read command —
	// one request whose response carries the post-write value.
	try
	{
		var rwBuf = new byte[2];
		client.ReadWrite(1, 1, rwBuf, new byte[] { 0x5D, 0x00 }); // write 93
		var rwValue = BinaryPrimitives.ReadUInt16LittleEndian(rwBuf);
		Console.WriteLine($"READWRITE {rwValue}");
		return rwValue == 93 ? 0 : 2;
	}
	catch (AdsErrorException e)
	{
		Console.WriteLine($"READWRITE-FAIL {(int)(uint)e.ErrorCode}");
		return 2;
	}
}

static int RunNotify(string[] args)
{
	if (args.Length < 4)
	{
		Console.Error.WriteLine("usage: RouterInterop notify <netId> <amsPort> <symbolPath>");
		return 1;
	}

	using var client = new AdsClient();
	int notified = 0;
	ushort notifiedValue = 0;
	client.AdsNotification += (_, e) =>
	{
		if (e.Data.Length >= 2)
		{
			notifiedValue = BinaryPrimitives.ReadUInt16LittleEndian(e.Data.Span);
		}
		Interlocked.Exchange(ref notified, 1);
	};

	client.Connect(args[1], ushort.Parse(args[2]));

	// The official by-path registration: the client resolves the symbol path
	// to a handle and registers on ADSIGRP_SYM_VALBYHND.
	var settings = new NotificationSettings(AdsTransMode.OnChange,
		TimeSpan.FromMilliseconds(50), TimeSpan.FromMilliseconds(500));
	uint handle = client.AddDeviceNotification(args[3], 2, settings, null);
	Console.WriteLine($"NOTIF-REGISTERED {handle}");
	Console.Out.Flush();

	// Wait for the first push (the Go test writes the symbol to trigger it).
	var sw = Stopwatch.StartNew();
	while (sw.ElapsedMilliseconds < 5000)
	{
		if (Volatile.Read(ref notified) == 1)
		{
			Console.WriteLine($"NOTIFIED {handle} {notifiedValue}");
			Console.Out.Flush();
			return 0;
		}
		Thread.Sleep(25);
	}

	Console.WriteLine("NOTIFY-TIMEOUT");
	return 2;
}

/// <summary>
/// A minimal official server: raw uint16 read/write on index group 1,
/// offset 1 (initial value 42), plus the ReadWrite command on the same
/// address. No symbols — the Go interop test drives it through raw
/// index-group commands, which is exactly what the router forwards between
/// the stacks.
/// </summary>
sealed class InteropServer : AdsServer
{
	private ushort _value = 42;

	public InteropServer(ushort port, string name) : base(port, name)
	{
	}

	protected override Task<ResultReadBytes> OnReadAsync(AmsAddress sender, uint invokeId,
		uint indexGroup, uint indexOffset, int readLength, CancellationToken cancel)
	{
		if (indexGroup == 1 && indexOffset == 1 && readLength >= 2)
		{
			var buf = new byte[readLength];
			BinaryPrimitives.WriteUInt16LittleEndian(buf, _value);
			return Task.FromResult(ResultReadBytes.CreateSuccess(buf, invokeId));
		}
		return Task.FromResult(ResultReadBytes.CreateError(AdsErrorCode.DeviceSymbolNotFound, invokeId));
	}

	protected override Task<ResultWrite> OnWriteAsync(AmsAddress sender, uint invokeId,
		uint indexGroup, uint indexOffset, ReadOnlyMemory<byte> writeData, CancellationToken cancel)
	{
		if (indexGroup == 1 && indexOffset == 1 && writeData.Length >= 2)
		{
			_value = BinaryPrimitives.ReadUInt16LittleEndian(writeData.Span);
			return Task.FromResult(new ResultWrite(AdsErrorCode.NoError, invokeId));
		}
		return Task.FromResult(new ResultWrite(AdsErrorCode.DeviceSymbolNotFound, invokeId));
	}

	// ReadWrite (ADS command 0x09): official write-then-read semantics —
	// apply the write, then answer with the new value. The base class
	// replies ServiceNotSupported (0x701) unless this is overridden.
	protected override Task<ResultReadWriteBytes> OnReadWriteAsync(AmsAddress sender, uint invokeId,
		uint indexGroup, uint indexOffset, int readLength, ReadOnlyMemory<byte> writeData, CancellationToken cancel)
	{
		if (indexGroup == 1 && indexOffset == 1 && readLength >= 2)
		{
			if (writeData.Length >= 2)
			{
				_value = BinaryPrimitives.ReadUInt16LittleEndian(writeData.Span);
			}
			var buf = new byte[readLength];
			BinaryPrimitives.WriteUInt16LittleEndian(buf, _value);
			return Task.FromResult(ResultReadWriteBytes.CreateSuccess(buf, invokeId));
		}
		return Task.FromResult(ResultReadWriteBytes.CreateError(AdsErrorCode.DeviceSymbolNotFound, invokeId));
	}
}