#!/usr/bin/env python3
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Print (never execute) official ROCm container commands; no cloud mutations."""
import argparse
import json
import re
import shlex


def image_ref(value, repository):
    if not re.fullmatch(re.escape(repository) + r'@sha256:[0-9a-f]{64}', value):
        raise ValueError('require an immutable official ' + repository + ' digest')
    return value


def command(mode, image):
    if mode != 'serve':
        raise ValueError('Axolotl training is retired in v4.5; replacement deferred to v4.6')
    image_ref(image, 'rocm/vllm')
    args = ['docker', 'run', '--rm', '--name', 'amd359-' + mode,
            '--device=/dev/kfd', '--device=/dev/dri', '--group-add=video',
            '--shm-size=32g', '-v', '/workspace/amd359:/data']
    args += ['-p', '127.0.0.1:18590:8000', '--entrypoint', 'python', image,
             '-m', 'vllm.entrypoints.openai.api_server', '--host', '0.0.0.0',  # noqa: S104  # nosec B104 -- Docker publishes this container port only on host loopback.
             '--port', '8000', '--model', '/data/base', '--served-model-name',
             'qwen-base', '--dtype', 'bfloat16', '--max-model-len', '8192',
             '--max-num-seqs', '128',
             '--enable-lora', '--lora-modules', 'qwen-amd-ft=/data/adapter',
             '--max-lora-rank', '8', '--gpu-memory-utilization', '0.90']
    return args


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('mode', choices=['serve'])
    parser.add_argument('--image', required=True)
    parser.add_argument('--json', action='store_true')
    a = parser.parse_args()
    try:
        args = command(a.mode, a.image)
    except ValueError as error:
        parser.error(str(error))
    print(json.dumps(args) if a.json else shlex.join(args))


if __name__ == '__main__':
    main()
