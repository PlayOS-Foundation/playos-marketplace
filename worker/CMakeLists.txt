cmake_minimum_required(VERSION 3.10)
project(playos-store-worker C)

set(CMAKE_C_STANDARD 99)
set(CMAKE_C_STANDARD_REQUIRED ON)

set(PLAYOS_RUNTIME_DIR "${CMAKE_CURRENT_SOURCE_DIR}/../../playos-runtime"
    CACHE PATH "Path to the playos-runtime checkout (host builds)")
set(PLAYOS_VERIFY_INCLUDE_DIR "${PLAYOS_RUNTIME_DIR}/include"
    CACHE PATH "Include directory containing playos-runtime/verify.h")
if(NOT PLAYOS_VERIFY_LIB)
    find_library(PLAYOS_VERIFY_LIB NAMES playos-verify
        HINTS "${PLAYOS_RUNTIME_DIR}/build" "${PLAYOS_RUNTIME_DIR}/build-host"
        NO_DEFAULT_PATH)
endif()
if(NOT PLAYOS_VERIFY_LIB)
    message(FATAL_ERROR
        "libplayos-verify not found; build playos-runtime first or pass "
        "-DPLAYOS_VERIFY_LIB=/path/to/libplayos-verify.a")
endif()

find_package(CURL REQUIRED)

add_executable(playos-store-worker
    src/main.c
    src/http.c
    src/icon.c
)
target_include_directories(playos-store-worker PRIVATE
    ${CMAKE_CURRENT_SOURCE_DIR}/src
    ${PLAYOS_VERIFY_INCLUDE_DIR}
)
target_link_libraries(playos-store-worker PRIVATE
    ${PLAYOS_VERIFY_LIB}
    CURL::libcurl
)
target_compile_definitions(playos-store-worker PRIVATE
    _POSIX_C_SOURCE=200809L
    _DEFAULT_SOURCE
)
if(CMAKE_C_COMPILER_ID MATCHES "GNU|Clang")
    target_compile_options(playos-store-worker PRIVATE -Wall -Wextra)
endif()

install(TARGETS playos-store-worker RUNTIME DESTINATION bin)

option(BUILD_TESTS "Build host tests" ON)
if(BUILD_TESTS)
    enable_testing()
    add_executable(test-worker tests/test_worker.c src/icon.c)
    target_include_directories(test-worker PRIVATE
        ${CMAKE_CURRENT_SOURCE_DIR}/src
        ${PLAYOS_VERIFY_INCLUDE_DIR}
    )
    target_compile_definitions(test-worker PRIVATE
        _POSIX_C_SOURCE=200809L
        _DEFAULT_SOURCE
        PLAYOS_WORKER_BIN="$<TARGET_FILE:playos-store-worker>"
        WORKER_FIXTURE_DIR="${CMAKE_CURRENT_SOURCE_DIR}/tests/fixtures"
    )
    if(CMAKE_C_COMPILER_ID MATCHES "GNU|Clang")
        target_compile_options(test-worker PRIVATE -Wall -Wextra)
    endif()
    add_dependencies(test-worker playos-store-worker)
    add_test(NAME store-worker COMMAND test-worker)
endif()
