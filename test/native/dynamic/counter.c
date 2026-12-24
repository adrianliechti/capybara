// This library is loaded at startup. Both threads must start at 40.
static __thread int value = 40;

int count(int n) {
    return value += n;
}

int invoke(int (*callback)(int), int n) {
    return callback(count(n));
}
