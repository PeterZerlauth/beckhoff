// Cross-stack interop harness: drives the Go stack (router + server) through
// Beckhoff's official AdsLib. The C++ counterpart of the C# harness under
// ../csharp/RouterInterop.
//
// Modes print machine-readable lines on stdout; diagnostics and AdsLib's own
// log go to stderr. Errors exit with code 2.
//
//	harness client <routerHost:port> <serverNetId> <serverPort> <localNetId>
//	    reads index group 1, offset 1, writes 57 and reads it back, then
//	    ReadWrites 93 in one command (the official write-then-read):
//	        READ <value>
//	        WRITEREAD <value>
//	        READWRITE <value>
//
//	harness notify <routerHost:port> <serverNetId> <serverPort> <localNetId> <timeoutMs>
//	    subscribes to an on-change notification of the sample server's live
//	    counter — a 2-byte window at (1, 0) — and waits for the push the
//	    server's background task sends once a second:
//	        READY
//	        NOTIFY <value>
//
//	harness bench <routerHost:port> <serverNetId> <serverPort> <localNetId> [iterations]
//	    warmup plus self-timed read/write/round-trip loops (default 5000
//	    iterations), printed like the C# harness:
//	        BENCH <op> <iterations> <totalNanoseconds>
//
// Wiring: AdsLib dials the Go router for the server's NetId (the AdsDevice
// constructor adds the route) and sends data frames without a PortConnect
// handshake. The Go router adopts such a link by source IP, so localNetId
// must equal the NetId the router has configured for the remote; the harness
// sets it explicitly with AdsSetLocalAddress before the first request.

#include "AdsDevice.h"
#include "AdsLib.h"

#include <algorithm>
#include <chrono>
#include <condition_variable>
#include <cstdint>
#include <cstdlib>
#include <cstring>
#include <iostream>
#include <mutex>
#include <string>

namespace {

constexpr uint32_t kIndexGroup = 1;
constexpr uint32_t kIndexOffset = 1;
// The notify mode watches the sample server's live counter — a UDINT at
// (1, 0) — as a 2-byte window: the server's background task bumps it once a
// second and pushes on-change, so the scenario is self-contained.
constexpr uint32_t kNotifyIndexOffset = 0;
constexpr uint16_t kWriteValue = 57;
constexpr uint32_t kTimeoutMs = 5000;
constexpr int kBenchWarmup = 200;
constexpr int kBenchDefaultIterations = 5000;

[[noreturn]] void fail(const std::string &message)
{
	std::cerr << "ERROR " << message << std::endl;
	std::exit(2);
}

[[noreturn]] void usage(const char *program)
{
	std::cerr << "usage:\n"
		  << program << " client <routerHost:port> <serverNetId> <serverPort> <localNetId>\n"
		  << program
		  << " notify <routerHost:port> <serverNetId> <serverPort> <localNetId> <timeoutMs>\n"
		  << program
		  << " bench <routerHost:port> <serverNetId> <serverPort> <localNetId> [iterations]\n";
	std::exit(2);
}

AmsNetId parseNetId(const std::string &text)
{
	const auto netId = make_AmsNetId(text);
	const AmsNetId zero{};
	if (std::memcmp(netId.b, zero.b, sizeof(netId.b)) == 0) {
		fail("invalid NetId: " + text);
	}
	return netId;
}

uint16_t parsePort(const std::string &text)
{
	const auto value = std::atoll(text.c_str());
	if (value == 0 || value > 0xffff) {
		fail("invalid port: " + text);
	}
	return static_cast<uint16_t>(value);
}

// The notification callback runs on AdsLib's receiver thread. hUser is a
// uint32_t on the wire, so the state is a singleton rather than a heap
// pointer squeezed into 32 bits.
struct NotifyState {
	std::mutex mutex;
	std::condition_variable condition;
	bool received = false;
	uint16_t value = 0;
};

NotifyState g_notifyState;

void notifyCallback(const AmsAddr *,
		    const AdsNotificationHeader *pNotification,
		    uint32_t hUser)
{
	if (hUser != 1) {
		return;
	}
	uint16_t value = 0;
	std::memcpy(&value, pNotification + 1,
		    std::min<size_t>(sizeof(value),
				     pNotification->cbSampleSize));
	{
		std::lock_guard<std::mutex> lock(g_notifyState.mutex);
		g_notifyState.value = value;
		g_notifyState.received = true;
	}
	g_notifyState.condition.notify_one();
}

int runClient(int argc, char **argv)
{
	if (argc != 6) {
		usage(argv[0]);
	}
	bhf::ads::SetLocalAddress(parseNetId(argv[5]));

	AdsDevice device{ argv[2], parseNetId(argv[3]), parsePort(argv[4]) };
	device.SetTimeout(kTimeoutMs);

	uint16_t value = 0;
	uint32_t bytesRead = 0;
	auto error = device.ReadReqEx2(kIndexGroup, kIndexOffset, sizeof(value),
				       &value, &bytesRead);
	if (error != 0 || bytesRead != sizeof(value)) {
		fail("read: error " + std::to_string(error));
	}
	std::cout << "READ " << value << std::endl;

	error = device.WriteReqEx(kIndexGroup, kIndexOffset, sizeof(kWriteValue),
				  &kWriteValue);
	if (error != 0) {
		fail("write: error " + std::to_string(error));
	}

	error = device.ReadReqEx2(kIndexGroup, kIndexOffset, sizeof(value),
				  &value, &bytesRead);
	if (error != 0 || bytesRead != sizeof(value)) {
		fail("read-back: error " + std::to_string(error));
	}
	if (value != kWriteValue) {
		fail("read-back mismatch: got " + std::to_string(value) +
		     ", want " + std::to_string(kWriteValue));
	}
	std::cout << "WRITEREAD " << value << std::endl;

	// ReadWrite (ADS command 0x09): the official write-then-read command —
	// one request whose response carries the post-write value. A server
	// that read before writing would return 57 here instead.
	constexpr uint16_t kReadWriteValue = 93;
	uint16_t rwValue = 0;
	error = device.ReadWriteReqEx2(kIndexGroup, kIndexOffset, sizeof(rwValue),
				       &rwValue, sizeof(kReadWriteValue),
				       &kReadWriteValue, &bytesRead);
	if (error != 0 || bytesRead != sizeof(rwValue)) {
		fail("readwrite: error " + std::to_string(error));
	}
	if (rwValue != kReadWriteValue) {
		fail("readwrite mismatch: got " + std::to_string(rwValue) +
		     ", want " + std::to_string(kReadWriteValue));
	}
	std::cout << "READWRITE " << rwValue << std::endl;
	return 0;
}

int runNotify(int argc, char **argv)
{
	if (argc != 7) {
		usage(argv[0]);
	}
	bhf::ads::SetLocalAddress(parseNetId(argv[5]));

	AdsDevice device{ argv[2], parseNetId(argv[3]), parsePort(argv[4]) };
	device.SetTimeout(kTimeoutMs);

	const auto timeoutMs = std::atoll(argv[6]);
	if (timeoutMs <= 0) {
		fail("invalid timeout: " + std::string(argv[6]));
	}

	const AdsNotificationAttrib attrib{ sizeof(uint16_t),
					    ADSTRANS_SERVERONCHA, 0, { 0 } };
	const AdsHandle notification = device.GetHandle(
		kIndexGroup, kNotifyIndexOffset, attrib, &notifyCallback, 1);
	if (!notification) {
		fail("notification registration returned a zero handle");
	}

	std::cout << "READY" << std::endl;

	std::unique_lock<std::mutex> lock(g_notifyState.mutex);
	if (!g_notifyState.condition.wait_for(
		    lock, std::chrono::milliseconds(timeoutMs),
		    []() { return g_notifyState.received; })) {
		fail("no notification within " + std::to_string(timeoutMs) +
		     " ms");
	}
	std::cout << "NOTIFY " << g_notifyState.value << std::endl;
	return 0;
}

int64_t elapsedNanos(const std::chrono::steady_clock::time_point start)
{
	return std::chrono::duration_cast<std::chrono::nanoseconds>(
		       std::chrono::steady_clock::now() - start)
		.count();
}

int runBench(int argc, char **argv)
{
	if (argc != 6 && argc != 7) {
		usage(argv[0]);
	}
	bhf::ads::SetLocalAddress(parseNetId(argv[5]));

	AdsDevice device{ argv[2], parseNetId(argv[3]), parsePort(argv[4]) };
	device.SetTimeout(kTimeoutMs);

	int iterations = kBenchDefaultIterations;
	if (argc == 7) {
		iterations = std::atoi(argv[6]);
		if (iterations <= 0) {
			fail("invalid iterations: " + std::string(argv[6]));
		}
	}

	uint16_t value = 0;
	uint32_t bytesRead = 0;

	for (int i = 0; i < kBenchWarmup; i++) {
		if (device.ReadReqEx2(kIndexGroup, kIndexOffset, sizeof(value),
				      &value, &bytesRead) != 0) {
			fail("bench warmup read failed");
		}
		if (device.WriteReqEx(kIndexGroup, kIndexOffset, sizeof(value),
				      &value) != 0) {
			fail("bench warmup write failed");
		}
	}

	auto start = std::chrono::steady_clock::now();
	for (int i = 0; i < iterations; i++) {
		if (device.ReadReqEx2(kIndexGroup, kIndexOffset, sizeof(value),
				      &value, &bytesRead) != 0) {
			fail("bench read failed");
		}
	}
	const auto readNanos = elapsedNanos(start);

	start = std::chrono::steady_clock::now();
	for (int i = 0; i < iterations; i++) {
		if (device.WriteReqEx(kIndexGroup, kIndexOffset, sizeof(value),
				      &value) != 0) {
			fail("bench write failed");
		}
	}
	const auto writeNanos = elapsedNanos(start);

	start = std::chrono::steady_clock::now();
	for (int i = 0; i < iterations; i++) {
		if (device.ReadReqEx2(kIndexGroup, kIndexOffset, sizeof(value),
				      &value, &bytesRead) != 0) {
			fail("bench round-trip read failed");
		}
		if (device.WriteReqEx(kIndexGroup, kIndexOffset, sizeof(value),
				      &value) != 0) {
			fail("bench round-trip write failed");
		}
	}
	const auto roundTripNanos = elapsedNanos(start);

	std::cout << "BENCH read " << iterations << " " << readNanos << std::endl;
	std::cout << "BENCH write " << iterations << " " << writeNanos << std::endl;
	std::cout << "BENCH roundtrip " << iterations << " " << roundTripNanos
		  << std::endl;
	return 0;
}

} // namespace

int main(int argc, char **argv)
{
	try {
		if (argc < 2) {
			usage(argv[0]);
		}
		const std::string mode = argv[1];
		if (mode == "client") {
			return runClient(argc, argv);
		}
		if (mode == "notify") {
			return runNotify(argc, argv);
		}
		if (mode == "bench") {
			return runBench(argc, argv);
		}
		std::cerr << "unknown mode: " << mode << std::endl;
		usage(argv[0]);
	} catch (const AdsException &ex) {
		fail(std::string("AdsException ") +
		     std::to_string(ex.errorCode) + ": " + ex.what());
	} catch (const std::exception &ex) {
		fail(ex.what());
	}
	return 0;
}