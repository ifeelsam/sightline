import Foundation

/// A lock that one thread may take twice, and that threads can wait on.
/// Foundation has each of these, but not together.
final class Monitor {
    private var mutex = UnsafeMutablePointer<pthread_mutex_t>.allocate(capacity: 1)
    private var cond = UnsafeMutablePointer<pthread_cond_t>.allocate(capacity: 1)

    init() {
        var attr = pthread_mutexattr_t()
        pthread_mutexattr_init(&attr)
        pthread_mutexattr_settype(&attr, PTHREAD_MUTEX_RECURSIVE)
        pthread_mutex_init(mutex, &attr)
        pthread_mutexattr_destroy(&attr)
        pthread_cond_init(cond, nil)
    }

    deinit {
        pthread_mutex_destroy(mutex)
        pthread_cond_destroy(cond)
        mutex.deallocate()
        cond.deallocate()
    }

    func locked<T>(_ body: () throws -> T) rethrows -> T {
        pthread_mutex_lock(mutex)
        defer { pthread_mutex_unlock(mutex) }
        return try body()
    }

    func wakeAll() { pthread_cond_broadcast(cond) }

    /// Call only while holding the lock once: waiting gives up one level of it.
    func wait() { pthread_cond_wait(cond, mutex) }

    func wait(until deadline: Double) {
        let left = deadline - now()
        if left <= 0 { return }
        var t = timespec(tv_sec: Int(left), tv_nsec: Int((left - Double(Int(left))) * 1e9))
        pthread_cond_timedwait_relative_np(cond, mutex, &t)
    }
}

/// Seconds on a clock that only goes forward; the camera's timestamps use the same one.
func now() -> Double { Double(clock_gettime_nsec_np(CLOCK_UPTIME_RAW)) / 1e9 }

func startThread(_ name: String, _ body: @escaping () -> Void) {
    let t = Thread(block: body)
    t.name = name
    t.qualityOfService = .userInitiated
    t.start()
}
