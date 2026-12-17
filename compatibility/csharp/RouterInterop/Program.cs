// RouterInterop: the official C# stack as a counterpart for the Go router's
// compatibility tests. Four modes, all speaking the official AMS/TCP protocol:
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
//	bench <netId> <amsPort> [iters]
//	                                — connects via the local router and times
//	                                every official ADS command end to end,
//	                                printing one "BENCH <op> <iters> <nanos>"
//	                                line per command for the Go benchmark
//	                                driver (benchmark/csharp_test.go). See
//	                                benchmark/README.md for the methodology.
//	struct write <netId> <amsPort> <ig> <offset> <hex>
//	struct read  <netId> <amsPort> <ig> <offset> <size>
//	                                — raw byte read/write at an index-group
//	                                address through the official stack, for
//	                                the typed-wire compatibility test
//	                                (compatibility/struct_test.go): write
//	                                prints STRUCTWROTE <code>, read prints
//	                                STRUCTREAD 0 <hex> <float interpretations>.
//
// Exit codes: 0 on success, 1 on usage/setup errors, 2 on protocol failure
// (an unexpected error code or value).
using System.Buffers.Binary;
using System.Diagnostics;
using System.Globalization;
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
	case "bench":
		return RunBench(args);
	case "struct":
		return RunStruct(args);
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

static int RunBench(string[] args)
{
	// Bench iterations default to the C++ harness's, so the two are directly
	// comparable; the Go driver may override.
	const int kBenchWarmup = 200;
	const int kBenchIterations = 5000;

	if (args.Length < 3)
	{
		Console.Error.WriteLine("usage: RouterInterop bench <netId> <amsPort> [iterations]");
		return 1;
	}

	int iterations = kBenchIterations;
	if (args.Length > 3 && !int.TryParse(args[3], out iterations))
	{
		Console.Error.WriteLine($"invalid iterations: {args[3]}");
		return 1;
	}
	if (iterations <= 0)
	{
		Console.Error.WriteLine("invalid iterations");
		return 1;
	}

	using var client = new AdsClient();
	client.Connect(args[1], ushort.Parse(args[2]));

	const uint ig = 1;
	const uint offset = 1;
	const int size = 2;
	var readBuf = new byte[size]; // the ReadWrite command reads its response here
	var writeData = new byte[] { 0x39, 0x05 };
	var pushData = new byte[] { 1, 0 };

	// Convert an elapsed tick count to nanoseconds. Dividing before the
	// multiply keeps the intermediate product inside Int64 even at a high
	// stopwatch frequency.
	long TicksToNanos(long ticks)
	{
		long freq = Stopwatch.Frequency;
		return (ticks / freq) * 1_000_000_000L + (ticks % freq) * 1_000_000_000L / freq;
	}

	// Warm up the connection and the read/write paths so measured iterations
	// are not penalised by cold caches or lazy client setup.
	for (int i = 0; i < kBenchWarmup; i++)
	{
		client.ReadAsResult(ig, offset, size);
		client.Write(ig, offset, writeData);
	}

	// Time one loop of body over `iterations` iterations and print it in the
	// C++ harness's BENCH format so the Go driver parses both identically.
	void Bench(string op, Action body)
	{
		long start = Stopwatch.GetTimestamp();
		for (int i = 0; i < iterations; i++) body();
		Console.WriteLine($"BENCH {op} {iterations} {TicksToNanos(Stopwatch.GetTimestamp() - start)}");
	}

	// 0x01 Read Device Info: the server answers with its name and version.
	Bench("readdeviceinfo", () => client.ReadDeviceInfo());

	// 0x02 Read.
	Bench("read", () => client.ReadAsResult(ig, offset, size));

	// 0x03 Write.
	Bench("write", () => client.Write(ig, offset, writeData));

	// 0x04 Read State.
	Bench("readstate", () => client.ReadState());

	// 0x05 Write Control: repeatedly write the same valid state. No state
	// notification is registered, so this measures the command round trip.
	var state = new StateInfo(AdsState.Run, 0);
	Bench("writecontrol", () => client.WriteControl(state));

	// 0x06 Add Device Notification: time the registration, then delete it
	// outside the timed region so repeated iterations cannot leak
	// server-side notifications.
	var settings = new NotificationSettings(AdsTransMode.OnChange,
		TimeSpan.FromMilliseconds(50), TimeSpan.FromMilliseconds(500));
	long addTotal = 0;
	for (int i = 0; i < iterations; i++)
	{
		long t0 = Stopwatch.GetTimestamp();
		uint handle = client.AddDeviceNotification(ig, offset, size, settings, null);
		addTotal += Stopwatch.GetTimestamp() - t0;
		client.DeleteDeviceNotification(handle);
	}
	Console.WriteLine($"BENCH addnotification {iterations} {TicksToNanos(addTotal)}");

	// 0x07 Delete Device Notification: register a fresh notification as
	// untimed setup, then time only its deletion.
	long delTotal = 0;
	for (int i = 0; i < iterations; i++)
	{
		uint handle = client.AddDeviceNotification(ig, offset, size, settings, null);
		long t0 = Stopwatch.GetTimestamp();
		client.DeleteDeviceNotification(handle);
		delTotal += Stopwatch.GetTimestamp() - t0;
	}
	Console.WriteLine($"BENCH deletenotification {iterations} {TicksToNanos(delTotal)}");

	// 0x09 Read Write: the official write-then-read command in one request.
	Bench("readwrite", () => client.ReadWrite(ig, offset, readBuf, writeData));

	// Write+Read round trip: not a separate command, but the single-number
	// proxy for request latency the Go and C++ baselines also report.
	Bench("roundtrip", () =>
	{
		client.Write(ig, offset, writeData);
		client.ReadAsResult(ig, offset, size);
	});

	// 0x08 Device Notification push, measured end to end. A one-way push
	// cannot be isolated from the client side (the trigger and the delivery
	// are in different processes), so this times a triggering write through
	// to the pushed notification: issue Write, then stop the clock when the
	// on-change notification for (1,1) arrives. The Go server pushes the
	// notification before answering the write, so the arrival is captured
	// here rather than inferred from the write response. This is the
	// change-to-observe latency, not the server-side one-way delivery the Go
	// baseline isolates; benchmark/README.md spells out the difference.
	// Run last: its alternating writes would otherwise perturb the value the
	// earlier write/readwrite benchmarks use.
	long notifStamp = 0;
	client.AdsNotification += (_, _) =>
		Interlocked.Exchange(ref notifStamp, Stopwatch.GetTimestamp());
	uint pushHandle = client.AddDeviceNotification(ig, offset, size, settings, null);

	long pushTotal = 0;
	for (int i = 0; i < iterations; i++)
	{
		// Alternate the written value so every write changes the monitored
		// sample and therefore pushes (the server dedups unchanged values).
		pushData[0] = (byte)(i % 2 == 0 ? 1 : 2);
		Interlocked.Exchange(ref notifStamp, 0);
		long t0 = Stopwatch.GetTimestamp();
		client.Write(ig, offset, pushData);
		long notifT = Volatile.Read(ref notifStamp);
		if (notifT == 0)
		{
			// The push should land before the write response; wait briefly as
			// a fallback rather than mis-attributing a later notification.
			long deadline = Stopwatch.GetTimestamp() + Stopwatch.Frequency;
			while (Volatile.Read(ref notifStamp) == 0 && Stopwatch.GetTimestamp() < deadline)
				Thread.SpinWait(64);
			notifT = Volatile.Read(ref notifStamp);
			if (notifT == 0)
			{
				Console.Error.WriteLine("notification push did not arrive");
				return 2;
			}
		}
		pushTotal += notifT - t0;
	}
	client.DeleteDeviceNotification(pushHandle);
	Console.WriteLine($"BENCH notificationpush {iterations} {TicksToNanos(pushTotal)}");

	Console.Out.Flush();
	return 0;
}

static int RunStruct(string[] args)
{
	// Raw byte read/write at an index-group address, for the typed-wire
	// compatibility test: the Go typed encoder's output must arrive here
	// verbatim, and bytes written here must decode through the Go typed
	// reader. Floats are printed with the official stack's little-endian
	// interpretation so the Go test can cross-check both hex and values.
	//
	//	struct write <netId> <amsPort> <ig> <offset> <hex>
	//	struct read <netId> <amsPort> <ig> <offset> <size>
	if (args.Length < 2)
	{
		Console.Error.WriteLine("usage: RouterInterop struct <write|read> <netId> <amsPort> <ig> <offset> <hex|size>");
		return 1;
	}
	var mode = args[1];
	if (args.Length < 6)
	{
		Console.Error.WriteLine("usage: RouterInterop struct <write|read> <netId> <amsPort> <ig> <offset> <hex|size>");
		return 1;
	}
	var netId = args[2];
	var port = ushort.Parse(args[3]);
	var ig = uint.Parse(args[4]);
	var offset = uint.Parse(args[5]);

	using var client = new AdsClient();
	client.Connect(netId, port);

	try
	{
		switch (mode)
		{
			case "write":
				if (args.Length < 7)
				{
					Console.Error.WriteLine("struct write needs a hex payload");
					return 1;
				}
				client.Write(ig, offset, Convert.FromHexString(args[6]));
				Console.WriteLine("STRUCTWROTE 0");
				return 0;

			case "read":
				if (args.Length < 7 || !int.TryParse(args[6], out var size) || size <= 0)
				{
					Console.Error.WriteLine("struct read needs a positive size");
					return 1;
				}
				var buf = client.ReadAsResult(ig, offset, size).Data;
				var parts = new List<string> { Convert.ToHexString(buf.ToArray()).ToLowerInvariant() };
				for (int i = 0; i + 4 <= buf.Length; i += 4)
				{
					parts.Add(BinaryPrimitives.ReadSingleLittleEndian(buf.Span.Slice(i, 4))
						.ToString("R", CultureInfo.InvariantCulture));
				}
				Console.WriteLine($"STRUCTREAD 0 {string.Join(" ", parts)}");
				return 0;

			default:
				Console.Error.WriteLine($"unknown struct mode '{mode}'");
				return 1;
		}
	}
	catch (AdsErrorException e)
	{
		Console.WriteLine($"STRUCT{mode.ToUpperInvariant()}-FAIL {(int)(uint)e.ErrorCode}");
		return 2;
	}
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