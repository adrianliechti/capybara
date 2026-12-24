// The main program loads this library with dlopen.
static __thread int value = 5;

int multiply(int n) {
    return ++value * n;
}
