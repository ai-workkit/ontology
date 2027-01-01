# 실행 파일은 tools/image/build.sh가 이미지 밖에서 만듦. 기반에는 시스템 인증서와 시간대 자료만 있고 셸이 없음
# 기반은 bot-runtime의 이미지와 같은 것
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG TARGETARCH
COPY bin/image/${TARGETARCH}/ /
COPY types /definitions/types
COPY links /definitions/links
COPY actions /definitions/actions
COPY queries /definitions/queries
COPY schema /definitions/schema
# 배포 도구(bot-migrate)가 이 이미지 안에서 읽음
COPY migrations /migrations
ENV ONTOLOGY_DEFINITIONS_DIR=/definitions
USER 65532:65532
